.PHONY: lint-test plugins

lint-test:
	go test . -run '^TestLintTestGoroutines' -count=1

plugins:
	@tools=$$(mktemp); trap 'rm -f "$$tools"' EXIT; \
		go run . dump-tools > "$$tools"; \
		go run ./internal/cmd/generate-plugins -tools "$$tools"
