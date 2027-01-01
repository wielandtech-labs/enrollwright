# Tool versions. CI uses these too.
GOLANGCI_LINT_VERSION := v2.16.0
GOVULNCHECK_VERSION   := v1.11.0
GO_LICENSES_VERSION   := v2.0.1

# Dependency licenses compatible with AGPL-3.0-or-later. Anything else fails,
# including a license that can't be identified.
ALLOWED_LICENSES := MIT,BSD-2-Clause,BSD-3-Clause,ISC,0BSD,Apache-2.0,MPL-2.0,GPL-3.0,AGPL-3.0

LICENSE_LINE := // SPDX-License-Identifier: AGPL-3.0-or-later

VERSION := $(shell git describe --tags --always --dirty 2>/dev/null)
COMMIT  := $(shell git rev-parse HEAD 2>/dev/null)
DATE    := $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
# Set this if you build a changed version: every page of the dashboard links to it,
# because the AGPL gives its users a right to the exact source.
SOURCE_URL ?=
LDFLAGS := -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.date=$(DATE) -X main.source=$(SOURCE_URL)

.PHONY: check fmt fmt-check license-lines vet lint test vuln build cross-build licenses year ad-up ad-down test-ad test-browser

check: fmt-check license-lines vet lint test vuln

fmt:
	gofmt -w .

fmt-check:
	@files=$$(gofmt -l .) || exit 1; \
	if [ -n "$$files" ]; then \
		echo "Not formatted (run 'make fmt'):"; echo "$$files"; exit 1; \
	fi

license-lines:
	@failed=0; \
	for file in $$(git ls-files --cached --others --exclude-standard '*.go'); do \
		[ -f "$$file" ] || continue; \
		if [ "$$(head -n 1 "$$file")" != "$(LICENSE_LINE)" ]; then \
			echo "$$file: the first line must be: $(LICENSE_LINE)"; failed=1; \
		fi; \
	done; \
	exit $$failed

vet:
	go vet ./...

lint:
	go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION) run ./...

# The race detector needs a C compiler. The program itself never does. It is too slow
# for a rollover of a whole district, a school year and a large plan, so those run
# without it.
test:
	CGO_ENABLED=1 go test -race -timeout 20m -skip '^TestSchoolYear$$' ./...
	go test -run '^TestSchoolYear$$' ./cmd/enrollwright
	ENROLLWRIGHT_TEST_STUDENTS=10000 go test -run '^TestRolloverResumes$$' ./internal/apply
	ENROLLWRIGHT_TEST_STUDENTS=11000 go test -run '^TestLargePlanOpensQuickly$$' ./cmd/enrollwright

# A simulated school year in four districts, about a minute side by side. To repeat
# a failure, give the numbers that it printed.
YEAR_STUDENTS ?= 500
YEAR_SEED     ?= 34
YEAR_TIMEOUT  ?= 5m
YEAR_DISTRICT ?= .*

year:
	ENROLLWRIGHT_TEST_STUDENTS=$(YEAR_STUDENTS) ENROLLWRIGHT_TEST_SEED=$(YEAR_SEED) \
		go test -count=1 -v -timeout $(YEAR_TIMEOUT) -run '^TestSchoolYear$$/^$(YEAR_DISTRICT)$$' ./cmd/enrollwright

vuln:
	go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...

build:
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o bin/ ./cmd/enrollwright

cross-build:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build ./...
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build ./...

# Checked for both systems, because each can pull in different dependencies.
# The tidy check catches a dependency that go.mod lists but nothing imports.
licenses:
	go mod tidy -diff
	GOBIN="$(CURDIR)/bin" go install github.com/google/go-licenses/v2@$(GO_LICENSES_VERSION)
	GOOS=linux GOARCH=amd64 bin/go-licenses check --include_tests --allowed_licenses=$(ALLOWED_LICENSES) ./...
	GOOS=windows GOARCH=amd64 bin/go-licenses check --include_tests --allowed_licenses=$(ALLOWED_LICENSES) ./...

# A throwaway Active Directory domain in a container. ad-up replaces any earlier
# one. test-ad fails, instead of skipping, if there isn't one.
ad-up:
	scripts/ad-up.sh

ad-down:
	scripts/ad-down.sh

# Set ENROLLWRIGHT_AD_TEST to the full path of a settings file to test another
# domain, such as the one in docs/dev/windows-ad.md.
test-ad: export ENROLLWRIGHT_AD_TEST ?= $(CURDIR)/.ad-test/settings.json
test-ad:
	go test -count=1 -v ./internal/connector/ad/...

# Opens the dashboard in Chrome, with the keyboard only and with an accessibility
# check. Set ENROLLWRIGHT_TEST_BROWSER to the program if it isn't found.
test-browser: export ENROLLWRIGHT_TEST_BROWSER ?= $(firstword $(foreach name,google-chrome chromium chromium-browser,$(shell command -v $(name))))
test-browser:
	@[ -n "$$ENROLLWRIGHT_TEST_BROWSER" ] || { echo "Chrome is not installed, or ENROLLWRIGHT_TEST_BROWSER must name it."; exit 1; }
	go test -count=1 -v -run '^(TestOnlyWithKeys|TestFiltersInTheBrowser|TestRunsInTheBrowser|TestSheetInTheBrowser|TestAccessibility)$$' ./internal/web
