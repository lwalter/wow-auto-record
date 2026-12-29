APP_NAME := wow-auto-record
BIN_DIR := ./bin

GO := go
GOFLAGS := -trimpath

.PHONY: all
all: build

.PHONY: build
build:
	$(GO) build $(GOFLAGS) -o $(BIN_DIR)/$(APP_NAME) .

.PHONY: build-debug
build-debug:
	$(GO) build $(GOFLAGS) -gcflags="all=-N -l" -o $(BIN_DIR)/$(APP_NAME) .

.PHONY: build-release
build-release:
	$(GO) build $(GOFLAGS) -ldflags="-s -w" -o $(BIN_DIR)/$(APP_NAME) .


.PHONY: release
release: clean build-release
	mv $(BIN_DIR)/$(APP_NAME) ~/.local/bin/

.PHONY: run
run:
	$(GO) run .

.PHONY: tui
tui:
	@$(GO) run . tui

.PHONY: fmt
fmt:
	$(GO) fmt ./...

.PHONY: vet
vet:
	$(GO) vet ./...

.PHONY: clean
clean:
	rm -rf $(BIN_DIR)

.PHONY: test
test:
	$(GO) test ./...

.PHONY: tidy
tidy:
	$(GO) mod tidy

.PHONY: e2e
e2e:
ifndef WOW_INSTALL_PATH
	$(error WOW_INSTALL_PATH must be set to run e2e tests)
endif
	$(GO) run e2e_tests/tests.go --wait

