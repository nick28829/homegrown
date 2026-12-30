package control

import (
	"encoding/json"
	"net/http"
	"strconv"

	"homegrown.tech/internal/garden"
)

// Who may use a route.
const (
	anyone   = "anyone"    // no sign-in needed
	signedIn = "signed in" // what they see depends on their roles
	operator = "operator"
	viewer   = string(garden.Viewer) // these three in the project of the path
	develop  = string(garden.Developer)
	admin    = string(garden.Admin)
)

type route struct {
	pattern string
	who     string
	do      func(r *http.Request, by actor) (any, error)
}

func body(r *http.Request, v any) error {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		return failure{400, "damaged request: " + err.Error()}
	}
	return nil
}

// routes is the API for people and programs.
func (s *Server) routes() []route {
	return []route{
		{"POST /api/v1/login", anyone, func(r *http.Request, _ actor) (any, error) {
			var q garden.LoginRequest
			if err := body(r, &q); err != nil {
				return nil, err
			}
			return s.login(r.Context(), r, q)
		}},
		{"POST /api/v1/accept", anyone, func(r *http.Request, _ actor) (any, error) {
			var q garden.AcceptRequest
			if err := body(r, &q); err != nil {
				return nil, err
			}
			return s.accept(r.Context(), q)
		}},
		{"POST /api/v1/logout", signedIn, func(r *http.Request, by actor) (any, error) {
			if by.session == "" {
				return nil, failure{400, "there is no session to end"}
			}
			return nil, s.logout(r.Context(), by)
		}},
		{"POST /api/v1/factor", signedIn, func(r *http.Request, by actor) (any, error) {
			var password string
			if err := body(r, &password); err != nil {
				return nil, err
			}
			return s.newFactor(r.Context(), by, password)
		}},
		{"PUT /api/v1/factor", signedIn, func(r *http.Request, by actor) (any, error) {
			var code string
			if err := body(r, &code); err != nil {
				return nil, err
			}
			return nil, s.startFactor(r.Context(), by, code)
		}},
		{"DELETE /api/v1/factor", signedIn, func(r *http.Request, by actor) (any, error) {
			var code string
			if err := body(r, &code); err != nil {
				return nil, err
			}
			return nil, s.stopFactor(r.Context(), by, code)
		}},
		{"GET /api/v1/me", signedIn, func(r *http.Request, by actor) (any, error) { return s.me(r.Context(), by) }},

		{"GET /api/v1/status", operator, func(r *http.Request, _ actor) (any, error) { return s.status(r.Context()) }},
		{"POST /api/v1/tokens", operator, func(r *http.Request, by actor) (any, error) {
			t, err := s.newToken(r.Context(), by)
			return t.String(), err
		}},
		{"DELETE /api/v1/nodes/{name}", operator, func(r *http.Request, by actor) (any, error) {
			return nil, s.removeNode(r.Context(), by, r.PathValue("name"))
		}},
		{"PUT /api/v1/window", operator, func(r *http.Request, by actor) (any, error) {
			var w garden.Window
			if err := body(r, &w); err != nil {
				return nil, err
			}
			return nil, s.setWindow(r.Context(), by, w)
		}},
		{"PUT /api/v1/domain", operator, func(r *http.Request, by actor) (any, error) {
			var d string
			if err := body(r, &d); err != nil {
				return nil, err
			}
			return nil, s.setDomain(r.Context(), by, d)
		}},
		{"PUT /api/v1/gateways/{name}", operator, func(r *http.Request, by actor) (any, error) {
			return nil, s.setGateway(r.Context(), by, r.PathValue("name"), true)
		}},
		{"DELETE /api/v1/gateways/{name}", operator, func(r *http.Request, by actor) (any, error) {
			return nil, s.setGateway(r.Context(), by, r.PathValue("name"), false)
		}},
		{"GET /api/v1/users", operator, func(r *http.Request, _ actor) (any, error) { return s.users(r.Context()) }},
		{"POST /api/v1/users/{name}", operator, func(r *http.Request, by actor) (any, error) {
			var q garden.User
			if err := body(r, &q); err != nil {
				return nil, err
			}
			return s.addUser(r.Context(), by, r.PathValue("name"), q.Operator)
		}},
		{"POST /api/v1/users/{name}/invitation", operator, func(r *http.Request, by actor) (any, error) {
			return s.invite(r.Context(), by, r.PathValue("name"))
		}},
		{"DELETE /api/v1/users/{name}", operator, func(r *http.Request, by actor) (any, error) {
			return nil, s.removeUser(r.Context(), by, r.PathValue("name"))
		}},
		{"GET /api/v1/audit", operator, func(r *http.Request, _ actor) (any, error) {
			return s.audit(r.Context(), "", limit(r))
		}},

		{"GET /api/v1/projects", signedIn, func(r *http.Request, by actor) (any, error) { return s.projects(r.Context(), by) }},
		{"POST /api/v1/projects/{project}", operator, func(r *http.Request, by actor) (any, error) {
			return nil, s.addProject(r.Context(), by, r.PathValue("project"))
		}},
		{"DELETE /api/v1/projects/{project}", admin, func(r *http.Request, by actor) (any, error) {
			return nil, s.removeProject(r.Context(), by, r.PathValue("project"))
		}},
		{"PUT /api/v1/projects/{project}/members/{user}", admin, func(r *http.Request, by actor) (any, error) {
			var role garden.Role
			if err := body(r, &role); err != nil {
				return nil, err
			}
			if err := role.Check(); err != nil {
				return nil, failure{400, err.Error()}
			}
			return nil, s.setMember(r.Context(), by, r.PathValue("project"), r.PathValue("user"), role)
		}},
		{"DELETE /api/v1/projects/{project}/members/{user}", admin, func(r *http.Request, by actor) (any, error) {
			return nil, s.setMember(r.Context(), by, r.PathValue("project"), r.PathValue("user"), "")
		}},
		{"GET /api/v1/projects/{project}/tokens", admin, func(r *http.Request, _ actor) (any, error) {
			return s.machines(r.Context(), r.PathValue("project"))
		}},
		{"POST /api/v1/projects/{project}/tokens/{name}", admin, func(r *http.Request, by actor) (any, error) {
			var t garden.MachineToken
			if err := body(r, &t); err != nil {
				return nil, err
			}
			t.Project, t.Name = r.PathValue("project"), r.PathValue("name")
			return s.addMachine(r.Context(), by, t)
		}},
		{"DELETE /api/v1/projects/{project}/tokens/{name}", admin, func(r *http.Request, by actor) (any, error) {
			return nil, s.removeMachine(r.Context(), by, r.PathValue("project"), r.PathValue("name"))
		}},
		{"GET /api/v1/projects/{project}/audit", admin, func(r *http.Request, _ actor) (any, error) {
			return s.audit(r.Context(), r.PathValue("project"), limit(r))
		}},
		{"GET /api/v1/projects/{project}/secrets", viewer, func(r *http.Request, _ actor) (any, error) {
			return s.secrets(r.Context(), r.PathValue("project"))
		}},
		{"PUT /api/v1/projects/{project}/secrets/{name}", develop, func(r *http.Request, by actor) (any, error) {
			var value string
			if err := body(r, &value); err != nil {
				return nil, err
			}
			return nil, s.setSecret(r.Context(), by, r.PathValue("project"), r.PathValue("name"), value)
		}},
		{"DELETE /api/v1/projects/{project}/secrets/{name}", develop, func(r *http.Request, by actor) (any, error) {
			return nil, s.removeSecret(r.Context(), by, r.PathValue("project"), r.PathValue("name"))
		}},
		{"GET /api/v1/projects/{project}/registries", viewer, func(r *http.Request, _ actor) (any, error) {
			return s.registries(r.Context(), r.PathValue("project"))
		}},
		{"PUT /api/v1/projects/{project}/registries/{host}", develop, func(r *http.Request, by actor) (any, error) {
			var v garden.Registry
			if err := body(r, &v); err != nil {
				return nil, err
			}
			v.Host = r.PathValue("host")
			return nil, s.setRegistry(r.Context(), by, r.PathValue("project"), v)
		}},
		{"DELETE /api/v1/projects/{project}/registries/{host}", develop, func(r *http.Request, by actor) (any, error) {
			return nil, s.removeRegistry(r.Context(), by, r.PathValue("project"), r.PathValue("host"))
		}},

		{"GET /api/v1/apps", signedIn, func(r *http.Request, by actor) (any, error) { return s.appStatus(r.Context(), by) }},
		{"PUT /api/v1/projects/{project}/apps/{name}", develop, func(r *http.Request, by actor) (any, error) {
			var a garden.App
			if err := body(r, &a); err != nil {
				return nil, err
			}
			a.Project, a.Name = r.PathValue("project"), r.PathValue("name")
			return nil, s.deploy(r.Context(), by, a)
		}},
		{"DELETE /api/v1/projects/{project}/apps/{name}", develop, func(r *http.Request, by actor) (any, error) {
			return nil, s.deleteApp(r.Context(), by, r.PathValue("project"), r.PathValue("name"))
		}},
		{"POST /api/v1/projects/{project}/apps/{name}/run", develop, func(r *http.Request, by actor) (any, error) {
			return nil, s.startTask(r.Context(), by, r.PathValue("project"), r.PathValue("name"))
		}},
		{"GET /api/v1/projects/{project}/volumes", viewer, func(r *http.Request, _ actor) (any, error) {
			return s.volumes(r.Context(), r.PathValue("project"))
		}},
		{"DELETE /api/v1/projects/{project}/volumes/{name}", develop, func(r *http.Request, by actor) (any, error) {
			return nil, s.removeVolumes(r.Context(), by, r.PathValue("project"), r.PathValue("name"))
		}},
		// The path has no project, so this checks the role itself.
		{"GET /api/v1/containers/{id}/logs", signedIn, func(r *http.Request, by actor) (any, error) {
			c, err := s.replica(r.Context(), r.PathValue("id"))
			if err != nil {
				return nil, err
			}
			if !by.may(c.Project, garden.Viewer) {
				return nil, noContainer(r.PathValue("id")) // do not tell that it exists
			}
			return s.cfg.Logs(r.Context(), c)
		}},
	}
}

func limit(r *http.Request) int {
	n, err := strconv.Atoi(r.URL.Query().Get("limit"))
	if err != nil || n < 1 {
		return 50
	}
	return min(n, maxAudit)
}

// People returns the API for people and programs. The administrator of this
// server uses it through a socket that only root can open, and may do
// everything. Everyone else has to sign in.
func (s *Server) People(root bool) http.Handler {
	m := http.NewServeMux()
	for _, t := range s.routes() {
		m.HandleFunc(t.pattern, handle(func(r *http.Request) (any, error) {
			by := actor{name: "root on " + s.cfg.Name, operator: true}
			if !root {
				by = actor{}
				if t.who != anyone {
					var err error
					if by, err = s.identify(r.Context(), r); err != nil {
						return nil, err
					}
				}
			}
			if err := permit(by, t.who, r.PathValue("project")); err != nil {
				return nil, err
			}
			v, err := t.do(r, by)
			if fromWeb(r) && err == nil {
				v = webResult(r, v)
			}
			return v, err
		}))
	}
	return m
}

// Browsers keep the session in a cookie that scripts cannot read.
const (
	webCookie = "__Host-homegrown"
	webHeader = "X-Homegrown-Web"
)

func fromWeb(r *http.Request) bool { return r.Header.Get(webHeader) != "" }

// cookied is an answer that also sets a cookie.
type cookied struct {
	v      any
	cookie http.Cookie
}

func webResult(r *http.Request, v any) any {
	c := http.Cookie{Name: webCookie, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode}
	if s, ok := v.(garden.Session); ok {
		c.Value, c.Expires = s.Secret, s.Expires
		s.Secret = ""
		return cookied{s, c}
	}
	if r.URL.Path == "/api/v1/logout" {
		c.MaxAge = -1
		return cookied{v, c}
	}
	return v
}

// permit decides whether someone may use a route.
func permit(by actor, who, project string) error {
	switch who {
	case anyone, signedIn:
		return nil
	case operator:
		if by.operator {
			return nil
		}
		return failure{403, "only operators may do this"}
	}
	if project != "" && by.may(project, garden.Role(who)) {
		return nil
	}
	return failure{403, "you need the role " + who + " in the project " + project + " for this"}
}
