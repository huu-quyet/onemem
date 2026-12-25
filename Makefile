.PHONY: build build-ui test-localmodel test lint vet sync-schema check-schema eval bench docker-build compose-check ci

IMAGE ?= onemem:dev

build:
	go build ./...

# The server with the web interface in it. Needs Node 22.12 or later and pnpm.
build-ui:
	cd web && pnpm install --frozen-lockfile && pnpm build
	go build -tags ui -o bin/ ./cmd/onemem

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
	go run ./tools/tsgen

check-schema:
	go run ./tools/syncschema -check
	go run ./tools/tsgen -check

# Three passes over the hand-written sets, report written to
# reports/. Needs a PostgreSQL superuser DSN. This
# measures the current fused pipeline; a lexical baseline needs -lexical-baseline.
eval:
	go run ./tools/memeval -dsn "$(ONEMEM_TEST_PG_DSN)" -repeats 3 -tag eval

# Retrieval benchmarks for pprof attribution.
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
