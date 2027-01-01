.PHONY: deps test check

deps: ## Start what the tests need
	docker compose up -d --wait

test: deps
	@# -count=1 because some tests build and run the real binary, and Go would
	@# reuse old results without noticing that it changed.
	go test -race -count=1 ./...

check:
	@test -z "$$(gofmt -l .)" || { gofmt -l .; echo "run gofmt -w ."; exit 1; }
	go vet ./...
