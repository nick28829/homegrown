ROUNDS ?= 1
ARCH = $(shell docker version -f '{{.Server.Arch}}')
# Namespaces and WireGuard need a privileged container. It gets no network.
RUN = docker run --rm --privileged --network none -v $(CURDIR)/results:/results net-proto

build:
	mkdir -p build results
	CGO_ENABLED=0 GOOS=linux GOARCH=$(ARCH) go build -o build/ ./agent ./sim
	docker build -q -t net-proto .

unit:
	CGO_ENABLED=0 GOOS=linux GOARCH=$(ARCH) go test -c -o build/unit ./agent
	docker run --rm -v $(CURDIR)/build:/build:ro alpine:3.23 /build/unit

torture: build
	$(RUN) -rounds $(ROUNDS) $(ARGS)

# The tester must fail when a mechanism is switched off, and for the right
# reason. $(1) mechanism, $(2) scenario, $(3) expected message.
define broken
$(RUN) -unsafe $(1) -only "$(2)" > results/selftest-$(1).log 2>&1; \
  if [ $$? -eq 1 ] && grep -q "$(3)" results/selftest-$(1).log; then echo "ok   $(1)"; \
  else echo "FAIL $(1)"; touch results/selftest-failed; fi
endef

selftest: build
	@rm -f results/selftest-failed
	@($(call broken,norelay,symmetric router,no traffic after)) & \
	($(call broken,nopunch,two homes,expected .direct.)) & \
	($(call broken,bigmtu,small packets only,does not get through\|transfer of 1 MB failed)) & \
	($(call broken,nocache,restart without the VM,expected .direct.)) & \
	($(call broken,nochallenge,stranger,the stranger received)) & \
	($(call broken,nohold,two homes,handshake must have failed)) & wait
	@! test -e results/selftest-failed

# Compares a direct connection with one through the relay.
speed: build
	$(RUN) -only speed

.PHONY: build unit torture selftest speed
