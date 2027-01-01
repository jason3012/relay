.PHONY: deps test check up down demo measure

deps: ## Start what the tests need
	docker compose up -d --wait

test: deps
	@# -count=1 because some tests build and run the real binary, and Go would
	@# reuse old results without noticing that it changed.
	go test -race -count=1 ./...

check:
	@test -z "$$(gofmt -l .)" || { gofmt -l .; echo "run gofmt -w ."; exit 1; }
	go vet ./...
	helm lint --quiet charts/relay

up: ## Run Relay on a local cluster
	scripts/up.sh

demo: up ## Start everything, break things during a burst, and report
	go run ./cmd/relaydemo run demo

measure: up ## Run every measurement and write docs/results.md
	go run ./cmd/relaydemo run

down: ## Delete the local cluster and everything in it
	kind delete cluster --name relay --kubeconfig .kube/config
