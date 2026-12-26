# Independent clusters that share the faults between them.
CLUSTERS ?= 4
ROUNDS ?= 5
SEED ?= 1
# Losing data without votes depends on timing, so it needs several attempts.
SELFTEST_ROUNDS ?= 4
IDS = $(shell seq 1 $(CLUSTERS))

build:
	mkdir -p build results
	CGO_ENABLED=0 GOOS=linux go build -o build/agent ./agent
	CGO_ENABLED=0 GOOS=linux go test -c -o build/agent.test ./agent
	go build -o build/torture ./torture
	docker build -q -t pgha-proto .

unit: build
	docker run --rm -v $(CURDIR)/build:/b:ro --entrypoint /b/agent.test pgha-proto -test.v

# Every fault runs once when ROUNDS * CLUSTERS >= 17.
torture: build
	@pids=; for i in $(IDS); do ( \
	  export CLUSTER=$$i; docker compose down -v -t 1; docker compose up -d --no-build; \
	  build/torture -cluster $$i -of $(CLUSTERS) -rounds $(ROUNDS) -seed $(SEED)$$i $(ARGS); rc=$$?; \
	  docker compose logs -t --no-color > results/cluster$$i-nodes.log 2>&1; \
	  [ $$rc -ne 0 ] || docker compose down -v -t 1; exit $$rc \
	) > results/cluster$$i.log 2>&1 & pids="$$pids $$!"; done; \
	rc=0; for p in $$pids; do wait $$p || rc=1; done; \
	grep -hE 'round|lost|FAILED|PASSED|confirmed|median|DIFFER|rows' $(IDS:%=results/cluster%.log); exit $$rc

# The tester must fail when the safety mechanisms are switched off.
selftest: build
	@( export CLUSTER=8 PGHA_UNSAFE_ASYNC=1; docker compose up -d --no-build; build/torture -cluster 8 -only "isolate primary" -rounds 1; echo "exit $$?"; docker compose down -v -t 1 ) > results/unsafe-async.log 2>&1 & \
	( export CLUSTER=9 PGHA_UNSAFE_NOVOTE=1; docker compose up -d --no-build; build/torture -cluster 9 -only "replica lags" -rounds $(SELFTEST_ROUNDS); echo "exit $$?"; docker compose down -v -t 1 ) > results/unsafe-novote.log 2>&1 & wait
	@grep -h round results/unsafe-*.log; grep -q "exit 1" results/unsafe-async.log && grep -q "exit 1" results/unsafe-novote.log && echo "selftest ok: both unsafe modes were caught"

down:
	for i in $(IDS); do CLUSTER=$$i docker compose down -v -t 1; done

.PHONY: build unit torture selftest down
