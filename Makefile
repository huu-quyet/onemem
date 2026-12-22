.PHONY: build test-localmodel test lint vet sync-schema check-schema eval bench docker-build compose-check ci

IMAGE ?= onemem:dev

build:
	go build ./...

# Needs ONEMEM_TEST_PG_DSN: a superuser DSN of a PostgreSQL server with pgvector.
# Tests clone their own databases there; without it the database tests skip.
test:
	go test ./...

lint:
	@out="$$(gofmt -l .)"; if [ -n "$$out" ]; then echo "$$out"; exit 1; fi

vet:
	go vet ./...

sync-schema:
	go run ./tools/syncschema -write

check-schema:
	go run ./tools/syncschema -check

# Phase 2 harness: three passes over the hand-written sets, report written to
# docs/reports/. Needs a PostgreSQL superuser DSN. This
# measures the current fused pipeline; a P0 baseline needs -lexical-baseline.
eval:
	go run ./tools/memeval -dsn "$(ONEMEM_TEST_PG_DSN)" -repeats 3 -tag eval

# Retrieval benchmarks for pprof attribution; see docs/testing.md §11.
bench:
	go test -run NoTestMatchesThisName -bench . -benchmem ./test/e2e/

# Needs a local OpenAI-compatible server (see docs/local-dev-models.md).
test-localmodel:
	go test -tags=localmodel ./test/localmodel/... -count=1

docker-build:
	docker build -f deploy/docker/Dockerfile -t $(IMAGE) .

# Requires POSTGRES_PASSWORD and ONEMEM_SERVE_PASSWORD so the compose file can interpolate.
compose-check:
	docker compose -f deploy/compose/compose.yaml config --quiet

ci: lint vet build test check-schema
