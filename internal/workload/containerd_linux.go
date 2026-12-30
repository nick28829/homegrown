package workload

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	containerd "github.com/containerd/containerd/v2/client"
	"github.com/containerd/containerd/v2/contrib/apparmor"
	"github.com/containerd/containerd/v2/contrib/seccomp"
	"github.com/containerd/containerd/v2/core/containers"
	"github.com/containerd/containerd/v2/core/images"
	"github.com/containerd/containerd/v2/core/mount"
	host "github.com/containerd/containerd/v2/pkg/apparmor"
	"github.com/containerd/containerd/v2/pkg/cio"
	"github.com/containerd/containerd/v2/pkg/namespaces"
	"github.com/containerd/containerd/v2/pkg/oci"
	"github.com/containerd/errdefs"
	specs "github.com/opencontainers/runtime-spec/specs-go"

	"homegrown.tech/internal/garden"
)

const (
	socket      = "/run/containerd/containerd.sock"
	snapshotter = "overlayfs"
	// Users of a container are other users on the server, and every container
	// has its own range of them.
	firstUser    = 1 << 20
	usersPerSlot = 1 << 16
)

// What Docker allows, without raw network access, device files and writing to
// the audit log.
var capabilities = []string{
	"CAP_CHOWN", "CAP_DAC_OVERRIDE", "CAP_FOWNER", "CAP_FSETID", "CAP_KILL", "CAP_NET_BIND_SERVICE",
	"CAP_SETFCAP", "CAP_SETGID", "CAP_SETPCAP", "CAP_SETUID", "CAP_SYS_CHROOT",
}

type runtime struct {
	client *containerd.Client

	mu    sync.Mutex
	fetch map[string]*sync.Mutex // one download per image at a time
}

// NewContainerd uses the server's containerd, which may still be starting.
func NewContainerd() (Runtime, error) {
	c, err := containerd.New(socket, containerd.WithDefaultNamespace("homegrown"), containerd.WithTimeout(0))
	if err != nil {
		return nil, err
	}
	return &runtime{client: c, fetch: map[string]*sync.Mutex{}}, nil
}

func space(ctx context.Context) context.Context { return namespaces.WithNamespace(ctx, "homegrown") }

func (r *runtime) Prepare(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(space(ctx), 5*time.Second)
	defer cancel()
	if _, err := r.client.Version(ctx); err != nil {
		return fmt.Errorf("containerd does not answer: %w", err)
	}
	if err := os.WriteFile("/proc/sys/net/ipv4/ip_forward", []byte("1"), 0o600); err != nil {
		return fmt.Errorf("the server cannot forward packets: %w", err)
	}
	return nil
}

func (r *runtime) Network(g netip.Prefix, node int, all []garden.Endpoint) error {
	c := exec.Command("nft", "-f", "-")
	c.Stdin = strings.NewReader(rules(g, node, all))
	if out, err := c.CombinedOutput(); err != nil {
		return fmt.Errorf("nft: %w: %s", err, out)
	}
	return nil
}

func (r *runtime) List(ctx context.Context) ([]string, error) {
	all, err := r.client.Containers(space(ctx))
	var ids []string
	for _, c := range all {
		ids = append(ids, c.ID())
	}
	return ids, err
}

func (r *runtime) Fetch(ctx context.Context, image string, login *garden.Registry) error {
	ctx = space(ctx)
	r.mu.Lock()
	one := r.fetch[image]
	if one == nil {
		one = &sync.Mutex{}
		r.fetch[image] = one
	}
	r.mu.Unlock()
	one.Lock()
	defer one.Unlock()
	if img, err := r.client.GetImage(ctx, image); err == nil {
		if ok, err := img.IsUnpacked(ctx, snapshotter); err == nil && ok {
			return nil
		}
	}
	_, err := r.client.Pull(ctx, image, containerd.WithResolver(resolver(login)), containerd.WithPullUnpack, containerd.WithPullSnapshotter(snapshotter))
	return err
}

// task returns nil if the container has no process.
func (r *runtime) task(ctx context.Context, id string) (containerd.Task, error) {
	c, err := r.client.LoadContainer(ctx, id)
	if err == nil {
		var t containerd.Task
		if t, err = c.Task(ctx, nil); err == nil {
			return t, nil
		}
	}
	if errdefs.IsNotFound(err) {
		return nil, nil
	}
	return nil, err
}

func (r *runtime) Running(ctx context.Context, id string) (bool, error) {
	ctx = space(ctx)
	t, err := r.task(ctx, id)
	if err != nil || t == nil {
		return false, err
	}
	s, err := t.Status(ctx)
	if errdefs.IsNotFound(err) {
		return false, nil
	}
	return s.Status == containerd.Running, err
}

func (r *runtime) Start(ctx context.Context, c Container) error {
	if err := r.Remove(ctx, c.ID, 0); err != nil {
		return err
	}
	// A cancelled start would leave parts behind.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(space(ctx)), time.Minute)
	defer cancel()
	img, err := r.client.GetImage(ctx, c.Spec.Pinned)
	if err != nil {
		return err
	}
	files := map[string]string{
		"resolv.conf": fmt.Sprintf("nameserver %v\nsearch %s\n", c.Gateway, Domain),
		"hosts":       fmt.Sprintf("127.0.0.1 localhost\n%v %s\n", c.Address, c.App),
	}
	number := c.Slot
	if c.Users != 0 { // files in volumes keep their owners
		number = c.Users
	}
	first := uint32(firstUser + number*usersPerSlot) //nolint:gosec // both are small
	var mounts []specs.Mount
	for path, dir := range c.Volumes {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		mounts = append(mounts, specs.Mount{Destination: path, Type: "bind", Source: dir, Options: []string{"rbind", "rw", "nosuid", "nodev"}})
	}
	slices.SortFunc(mounts, func(a, b specs.Mount) int { return strings.Compare(a.Destination, b.Destination) })
	for name, text := range files {
		file := filepath.Join(c.Dir, name)
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			return err
		}
		if err := os.Chmod(file, 0o644); err != nil { // despite the umask
			return err
		}
		mounts = append(mounts, specs.Mount{
			Destination: "/etc/" + name, Type: "bind", Source: file, Options: []string{"rbind", "ro", "nosuid", "nodev", "noexec"},
		})
	}
	users := []specs.LinuxIDMapping{{ContainerID: 0, HostID: first, Size: usersPerSlot}}
	memory := uint64(c.Spec.MemoryMB) << 20
	image := oci.WithImageConfig(img)
	if len(c.Spec.Command) > 0 {
		image = withCommand(img, c.Spec.Command)
	}
	opts := []oci.SpecOpts{
		image, somePath, oci.WithHostname(c.App), oci.WithEnv(c.Env), oci.WithMounts(mounts),
		oci.WithUserNamespace(users, users),
		oci.WithCapabilities(capabilities), oci.WithNoNewPrivileges,
		oci.WithMemoryLimit(memory), oci.WithMemorySwap(int64(memory)), oci.WithPidsLimit(4096),
		lowPorts, r.ownVolumes(c, first),
		seccomp.WithDefaultProfile(), // depends on the capabilities
	}
	if c.Spec.CPU > 0 {
		opts = append(opts, oci.WithCPUCFS(int64(c.Spec.CPU)*100, 100_000))
	}
	if host.HostSupports() {
		opts = append(opts, apparmor.WithDefaultProfile("homegrown-container"))
	}
	created, err := r.client.NewContainer(ctx, c.ID,
		containerd.WithImage(img),
		containerd.WithImageStopSignal(img, "SIGTERM"),
		containerd.WithSnapshotter(snapshotter),
		containerd.WithNewSnapshot(c.ID, img, containerd.WithUserNSRemapperLabels(users, users)),
		containerd.WithNewSpec(opts...),
	)
	if err != nil {
		return err
	}
	// Many images write to /dev/stderr, which opens the output once more.
	root := users[0].HostID
	t, err := created.NewTask(ctx, cio.LogFile(c.Log), containerd.WithUIDOwner(root), containerd.WithGIDOwner(root))
	if err == nil {
		if err = attach(int(t.Pid()), c); err == nil {
			err = t.Start(ctx)
		}
	}
	if err != nil {
		return errors.Join(err, r.Remove(ctx, c.ID, 0))
	}
	return nil
}

// withCommand replaces both the image's entrypoint and its arguments.
func withCommand(img containerd.Image, args []string) oci.SpecOpts {
	return func(ctx context.Context, c oci.Client, k *containers.Container, s *oci.Spec) error {
		if err := oci.WithImageConfigArgs(img, args)(ctx, c, k, s); err != nil {
			return err
		}
		s.Process.Args = args
		return nil
	}
}

// somePath sets PATH if the image does not.
func somePath(ctx context.Context, c oci.Client, k *containers.Container, s *oci.Spec) error {
	if slices.ContainsFunc(s.Process.Env, func(v string) bool { return strings.HasPrefix(v, "PATH=") }) {
		return nil
	}
	return oci.WithDefaultPathEnv(ctx, c, k, s)
}

// ownVolumes gives a new volume the owner and the mode of the directory that it
// covers in the image, as Docker does. Without one, it belongs to the user
// that the image runs as.
func (r *runtime) ownVolumes(c Container, first uint32) oci.SpecOpts {
	return func(ctx context.Context, _ oci.Client, k *containers.Container, s *oci.Spec) error {
		fresh := map[string]string{}
		for path, dir := range c.Volumes {
			i, err := os.Stat(dir)
			if err != nil {
				return err
			}
			if st, ok := i.Sys().(*syscall.Stat_t); ok && st.Uid == 0 {
				fresh[path] = dir
			}
		}
		if len(fresh) == 0 {
			return nil
		}
		mounts, err := r.client.SnapshotService(snapshotter).Mounts(ctx, k.SnapshotKey)
		if err != nil {
			return err
		}
		return mount.WithTempMount(ctx, mounts, func(at string) error {
			image, err := os.OpenRoot(at) // links in the image cannot lead out of it
			if err != nil {
				return err
			}
			defer func() { _ = image.Close() }()
			for path, dir := range fresh {
				u, mode := s.Process.User, os.FileMode(0o755)
				uid, gid := first+u.UID, first+u.GID
				if i, err := image.Stat(strings.TrimPrefix(path, "/")); err == nil && i.IsDir() {
					if st, ok := i.Sys().(*syscall.Stat_t); ok {
						mode, uid, gid = i.Mode()&(os.ModePerm|os.ModeSticky), inRange(st.Uid, first), inRange(st.Gid, first)
					}
				}
				if err := os.Chmod(dir, mode); err != nil { // despite the umask
					return err
				}
				// This comes last, because it marks the volume as prepared.
				if err := os.Chown(dir, int(uid), int(gid)); err != nil {
					return err
				}
			}
			return nil
		})
	}
}

// inRange returns the user on the server for a file of an image, which may
// have been changed to the container's range already.
func inRange(id, first uint32) uint32 {
	if id < usersPerSlot {
		return first + id
	}
	return id
}

func (r *runtime) Disk(ctx context.Context, id string) (int64, error) {
	u, err := r.client.SnapshotService(snapshotter).Usage(space(ctx), id)
	return u.Size, err
}

// lowPorts lets apps use port 80 without being root. The port only exists in
// the container's own network.
func lowPorts(_ context.Context, _ oci.Client, _ *containers.Container, s *oci.Spec) error {
	if s.Linux.Sysctl == nil {
		s.Linux.Sysctl = map[string]string{}
	}
	s.Linux.Sysctl["net.ipv4.ip_unprivileged_port_start"] = "0"
	return nil
}

func (r *runtime) Wait(ctx context.Context, id string) (Exit, error) {
	ctx = space(ctx)
	t, err := r.task(ctx, id)
	if err != nil {
		return Exit{}, err
	}
	if t == nil {
		return Exit{-1, "it was interrupted, maybe by a restart of the server"}, nil
	}
	ended, err := t.Wait(ctx)
	if err != nil {
		return Exit{}, err
	}
	s := <-ended
	if s.Error() != nil {
		return Exit{}, s.Error()
	}
	switch code := s.ExitCode(); code {
	case 137:
		return Exit{137, "it was killed, maybe because it used more memory than allowed"}, nil
	default:
		return Exit{int(code), fmt.Sprintf("it ended with code %d", code)}, nil
	}
}

func (r *runtime) Remove(ctx context.Context, id string, grace time.Duration) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(space(ctx)), grace+20*time.Second)
	defer cancel()
	c, err := r.client.LoadContainer(ctx, id)
	if errdefs.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	t, err := c.Task(ctx, nil)
	if err != nil && !errdefs.IsNotFound(err) {
		return err
	}
	if err == nil {
		ended, err := t.Wait(ctx)
		if err != nil {
			return err
		}
		if grace > 0 {
			sig, err := containerd.GetStopSignal(ctx, c, syscall.SIGTERM)
			if err != nil {
				return err
			}
			if err := t.Kill(ctx, sig); err == nil {
				select {
				case <-ended:
				case <-time.After(grace):
				}
			}
		}
		if _, err := t.Delete(ctx, containerd.WithProcessKill); err != nil && !errdefs.IsNotFound(err) {
			return err
		}
	}
	err = c.Delete(ctx, containerd.WithSnapshotCleanup)
	if errdefs.IsNotFound(err) {
		return nil
	}
	return err
}

func (r *runtime) Clean(ctx context.Context, keep []string) error {
	ctx = space(ctx)
	all, err := r.client.ListImages(ctx)
	if err != nil {
		return err
	}
	for _, i := range all {
		if !slices.Contains(keep, i.Name()) {
			if err := r.client.ImageService().Delete(ctx, i.Name(), images.SynchronousDelete()); err != nil && !errdefs.IsNotFound(err) {
				return err
			}
		}
	}
	return nil
}

func (r *runtime) Check(ctx context.Context, c Container) error { return Answers(ctx, c) }
