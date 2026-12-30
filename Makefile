GOLANGCI_LINT = golangci/golangci-lint:v2.16.0
GORELEASER = goreleaser/goreleaser:v2.20.7
NODE = node:24-alpine
SHELLCHECK = koalaman/shellcheck:v0.11.0
ACTIONLINT = github.com/rhysd/actionlint/cmd/actionlint@v1.7.12

# Run a tool from its image as the current user, so it leaves no root-owned files.
IN_DOCKER = docker run --rm -u $(shell id -u):$(shell id -g) -e HOME=/tmp -v $(CURDIR):/src -w /src

# The web interface becomes a part of the program.
ui:
	$(IN_DOCKER) $(NODE) sh -c "cd ui && npm ci --no-fund --no-audit && npm run build"

# The website of the project, from docs/ and website/, into website/dist/.
website:
	$(IN_DOCKER) -e BASE_PATH $(NODE) sh -c "cd website && npm ci --no-fund --no-audit && npm run build"

# docs/commands.md comes from the program itself.
docs:
	go test ./cmd/homegrown -run TestCommandReference -update

build:
	go build -o bin/homegrown ./cmd/homegrown

test:
	go test -race ./...

lint:
	$(IN_DOCKER) $(GOLANGCI_LINT) golangci-lint run
	$(IN_DOCKER) $(SHELLCHECK) scripts/check-commits.sh .githooks/commit-msg prototypes/failover/node.sh packaging/*.sh
	go run $(ACTIONLINT)
	for p in prototypes/*/; do (cd $$p && GOOS=linux go vet ./...) || exit 1; done

# Build all release files into dist/ without publishing anything.
snapshot: ui
	$(IN_DOCKER) $(GORELEASER) release --clean --snapshot

# Same for the tag that is checked out. The release workflow uploads the files.
dist: ui
	$(IN_DOCKER) $(GORELEASER) release --clean --skip=publish

# Check commit messages locally before CI does.
setup:
	git config core.hooksPath .githooks

.PHONY: ui website docs build test lint snapshot dist setup
