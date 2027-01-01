.PHONY: deps test check

deps: ## Start what the tests need
	docker compose up -d --wait

test: deps
	go test -race ./...

check:
	@test -z "$$(gofmt -l .)" || { gofmt -l .; echo "run gofmt -w ."; exit 1; }
	go vet ./...
