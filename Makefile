GO ?= go
NPM ?= npm
TEST_OUTPUT := .test-output

.PHONY: run test coverage test-frontend signing-key check-token release publish
run:
	$(GO) run -buildvcs=false ./cmd/tecnomail $(ARGS)

test:
	$(GO) test -race -timeout 60s ./...

coverage:
	mkdir -p "$(TEST_OUTPUT)"
	$(GO) test -timeout 60s -coverpkg=./... -coverprofile="$(TEST_OUTPUT)/coverage.out" ./...
	$(GO) tool cover -html="$(TEST_OUTPUT)/coverage.out" -o "$(TEST_OUTPUT)/coverage.html"
	$(GO) tool cover -func="$(TEST_OUTPUT)/coverage.out" > "$(TEST_OUTPUT)/coverage.txt"
	@awk '/^total:/ { print; if ($$NF+0 > 80) passed=1 } END { if (!passed) { print "A cobertura precisa superar 80%."; exit 1 } }' "$(TEST_OUTPUT)/coverage.txt"

test-frontend:
	mkdir -p "$(TEST_OUTPUT)"
	$(GO) test -c -buildvcs=false -o "$(TEST_OUTPUT)/browser-fixture$(shell $(GO) env GOEXE)" ./internal/web
	TECNOMAIL_E2E_FIXTURE="$(CURDIR)/$(TEST_OUTPUT)/browser-fixture$(shell $(GO) env GOEXE)" $(NPM) --prefix e2e test

# Run once. The private key stays outside the repository; commit pubkey.txt.
signing-key:
	$(GO) run -buildvcs=false ./cmd/tecnomail-release keygen

# The token and the signing key live outside the repository.
REPOSITORY := wkoch/tecnomail
TOKEN_FILE ?= $(or $(XDG_CONFIG_HOME),$(HOME)/.config)/tecnomail-release/token
READ_TOKEN = tr -d '[:space:]' < "$(TOKEN_FILE)"

# Reads one repository file, which needs the Contents permission and works
# before the first release exists. The token never appears in the arguments.
check-token:
	@test -s "$(TOKEN_FILE)" || { echo "Salve o token em $(TOKEN_FILE)"; exit 1; }
	@code=$$(printf 'header = "Authorization: Bearer %s"\n' "$$($(READ_TOKEN))" | \
		curl -sS --config - -o /dev/null -w '%{http_code}' "https://api.github.com/repos/$(REPOSITORY)/contents/go.mod"); \
	if [ "$$code" = 200 ]; then echo "Token aceito: lê $(REPOSITORY)."; \
	else echo "Token recusado (HTTP $$code). Confira o repositório e a permissão Contents: Read-only."; exit 1; fi

# make release VERSION=1.2.3 builds and signs the files for release v1.2.3.
# The token is embedded in the binaries: do not share them.
LDFLAGS = -s -w -X tecnomail/internal/update.Version=$(VERSION) -X tecnomail/internal/update.Repository=$(REPOSITORY) -X tecnomail/internal/update.Token=$$($(READ_TOKEN))
release: check-token
	@echo "$(VERSION)" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$$' || { echo "Use make release VERSION=1.2.3"; exit 1; }
	@grep -Eq '^[A-Za-z0-9+/]{43}=$$' internal/update/pubkey.txt || { echo "Gere a chave primeiro: make signing-key"; exit 1; }
	@echo "Compilando $(VERSION) para Linux e Windows"
	@CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -buildvcs=false -trimpath -ldflags "$(LDFLAGS)" -o dist/tecnomail-linux-amd64 ./cmd/tecnomail
	@CGO_ENABLED=0 GOOS=windows GOARCH=amd64 $(GO) build -buildvcs=false -trimpath -ldflags "$(LDFLAGS)" -o dist/tecnomail-windows-amd64.exe ./cmd/tecnomail
	$(GO) run -buildvcs=false ./cmd/tecnomail-release sign -version $(VERSION) -dir dist

# Publishes the committed and pushed code as the latest release.
publish:
	@test -z "$$(git status --porcelain)" || { echo "Faça commit das alterações antes de publicar."; exit 1; }
	@git fetch -q origin && test -n "$$(git branch -r --contains HEAD)" || { echo "Envie o commit com git push antes de publicar."; exit 1; }
	$(MAKE) release VERSION=$(VERSION)
	gh release create v$(VERSION) dist/tecnomail-linux-amd64 dist/tecnomail-windows-amd64.exe dist/update.json dist/update.json.sig \
		--repo $(REPOSITORY) --target "$$(git rev-parse HEAD)" --title "Tecnomail $(VERSION)" --generate-notes --latest
