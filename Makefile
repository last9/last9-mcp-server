.PHONY: lint-test plugins tare-badge

lint-test:
	go test . -run '^TestLintTestGoroutines' -count=1

tare-badge:
	go test -c -o .github/tare/last9.test .
	cd .github/tare && TARE_CLAUDE_TOKENIZER=local npx --yes tare-mcp@0.7.1 explain --strict --budget 90000 --tokenizer claude --timeout 15000 --badge budget.svg

plugins:
	@tools=$$(mktemp); trap 'rm -f "$$tools"' EXIT; \
		go run . dump-tools > "$$tools"; \
		go run ./internal/cmd/generate-plugins -tools "$$tools"
