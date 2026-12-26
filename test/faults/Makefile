ARCH = $(shell docker version -f '{{.Server.Arch}}')

# Namespaces and WireGuard need a privileged container. It gets no network.
# ARGS can be -only NAME, -rounds N or -parallel N.
test: build
	docker run --rm --privileged --network none -v $(CURDIR)/results:/results homegrown-faults $(ARGS)

build:
	mkdir -p build results
	CGO_ENABLED=0 GOOS=linux GOARCH=$(ARCH) go build -o build/homegrown ../../cmd/homegrown
	CGO_ENABLED=0 GOOS=linux GOARCH=$(ARCH) go build -o build/faults .
	docker build -q -f Dockerfile -t homegrown-faults build

.PHONY: test build
