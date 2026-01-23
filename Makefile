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
	$(GO) build $(GOFLAGS) -ldflags="-s -w" -o $(BIN_DIR)/$(APP_NAME) .
	mv $(BIN_DIR)/$(APP_NAME) ~/.local/bin/

.PHONY: run
run:
	$(GO) run .

.PHONY: fmt
fmt:
	$(GO) fmt ./...

.PHONY: vet
vet:
	$(GO) vet ./...

.PHONY: clean
clean:
	rm -rf $(BIN_DIR)

.PHONY: tidy
tidy:
	$(GO) mod tidy

.PHONY: e2e
e2e:
	$(GO) run e2e_tests/tests.go --wait

