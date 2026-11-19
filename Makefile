GO ?= go
NPM ?= npm
TEST_OUTPUT := .test-output

.PHONY: run test coverage test-frontend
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
