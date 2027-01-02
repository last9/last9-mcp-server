.PHONY: lint-test plugins tare-badge

lint-test:
	go test . -run '^TestLintTestGoroutines' -count=1

tare-badge:
	go test -c -o .github/tare/last9.test .
	cd .github/tare && TARE_CLAUDE_TOKENIZER=local npx --yes tare-mcp@0.8.0 --strict \
		--budget "$$(node -p 'require("./tare.config.json").profiles.standard.budget')" \
		--tokenizer claude --timeout 15000 --badge budget.svg

plugins:
	@tools=$$(mktemp); trap 'rm -f "$$tools"' EXIT; \
		go run . dump-tools > "$$tools"; \
		go run ./internal/cmd/generate-plugins -tools "$$tools"
