# Independent clusters that share the scenarios between them.
CLUSTERS ?= 3
ROUNDS ?= 1
SEED ?= 1
IDS = $(shell seq 1 $(CLUSTERS))

build:
	mkdir -p build results
	CGO_ENABLED=0 GOOS=linux go build -o build/gateway ./gateway
	go build -o build/torture ./torture
	docker build -q -t s3-proto-gateway .

unit:
	go test ./...

# Runs every scenario ROUNDS times. A failed cluster is left running.
torture: build
	@pids=; for i in $(IDS); do ( \
	  export CLUSTER=$$i; docker compose down -v -t 1; docker compose up -d --no-build; \
	  build/torture -cluster $$i -of $(CLUSTERS) -rounds $(ROUNDS) -seed $(SEED) $(ARGS); rc=$$?; \
	  docker compose logs -t --no-color > results/cluster$$i-nodes.log 2>&1; \
	  [ $$rc -ne 0 ] || docker compose down -v -t 1; exit $$rc \
	) > results/cluster$$i.log 2>&1 & pids="$$pids $$!"; done; \
	rc=0; for p in $$pids; do wait $$p || rc=1; done; \
	grep -hE '^[0-9:]{8} ' $(IDS:%=results/cluster%.log); exit $$rc

# One run without faults. $(1) cluster, $(2) name, $(3) environment, $(4) expected exit code.
define single
( export CLUSTER=$(1) $(3); docker compose up -d --no-build; build/torture -cluster $(1) -only "no fault"; rc=$$?; \
  docker compose logs -t --no-color > results/$(2)-nodes.log 2>&1; docker compose down -v -t 1; \
  [ $$rc -eq $(4) ] ) > results/$(2).log 2>&1 && echo "ok   $(2)" || { echo "FAIL $(2)"; touch results/selftest-failed; }
endef

# The tester must fail when a safety mechanism is switched off. "late" makes
# one gateway hear of a phase 5 seconds after the other, which must be harmless.
selftest: build
	@rm -f results/selftest-failed
	@$(call single,7,copier-may-overwrite,UNSAFE=overwrite,1) & $(call single,8,no-tombstones,UNSAFE=notombstone,1) & $(call single,9,no-freeze,UNSAFE=nofreeze DELAY=g2:move,1) & wait
	@$(call single,7,late-move,DELAY=g2:move,0) & $(call single,8,late-settle,DELAY=g1:settle,0) & $(call single,9,late-sweep,DELAY=g2:sweep,0) & wait
	@! test -e results/selftest-failed

down:
	for i in $(IDS); do CLUSTER=$$i docker compose down -v -t 1; done

.PHONY: build unit torture selftest down
