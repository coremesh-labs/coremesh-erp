# CoreMesh ERP – Fachplugins. Binaries nach der Namenskonvention des Resolvers:
# bin/plugins/<xx>/<name>-<version>-<os>-<arch>[.exe]
GOOS    ?= $(shell go env GOOS)
GOARCH  ?= $(shell go env GOARCH)
EXT     := $(if $(filter windows,$(GOOS)),.exe,)
BIN_DIR := bin

.PHONY: build test run tectonic llama pwa-bundle

build: tectonic llama
	go build -o $(BIN_DIR)/plugins/le/ledger-0.42.1-$(GOOS)-$(GOARCH)$(EXT) ./cmd/plugins/ledger
	go build -o $(BIN_DIR)/plugins/re/realestate-0.8.1-$(GOOS)-$(GOARCH)$(EXT) ./cmd/plugins/realestate
	go build -o $(BIN_DIR)/plugins/as/asset-0.5.0-$(GOOS)-$(GOARCH)$(EXT) ./cmd/plugins/asset
	go build -o $(BIN_DIR)/plugins/te/techobj-0.12.0-$(GOOS)-$(GOARCH)$(EXT) ./cmd/plugins/techobj
	go build -o $(BIN_DIR)/plugins/he/heatcost-0.3.1-$(GOOS)-$(GOARCH)$(EXT) ./cmd/plugins/heatcost
	go build -o $(BIN_DIR)/plugins/in/inspection-0.4.0-$(GOOS)-$(GOARCH)$(EXT) ./cmd/plugins/inspection
	go build -o $(BIN_DIR)/plugins/co/contract-0.63.2-$(GOOS)-$(GOARCH)$(EXT) ./cmd/plugins/contract
	go build -o $(BIN_DIR)/plugins/pr/procurement-0.28.1-$(GOOS)-$(GOARCH)$(EXT) ./cmd/plugins/procurement
	go build -o $(BIN_DIR)/plugins/op/opcost-0.8.2-$(GOOS)-$(GOARCH)$(EXT) ./cmd/plugins/opcost
	go build -o $(BIN_DIR)/plugins/ba/bank-0.17.0-$(GOOS)-$(GOARCH)$(EXT) ./cmd/plugins/bank
	go build -o $(BIN_DIR)/plugins/dm/dms-0.46.1-$(GOOS)-$(GOARCH)$(EXT) ./cmd/plugins/dms
	go build -o $(BIN_DIR)/plugins/te/template-0.19.2-$(GOOS)-$(GOARCH)$(EXT) ./cmd/plugins/template
	go build -o $(BIN_DIR)/plugins/pr/process-0.25.0-$(GOOS)-$(GOARCH)$(EXT) ./cmd/plugins/process
	go build -o $(BIN_DIR)/plugins/ex/export-0.24.2-$(GOOS)-$(GOARCH)$(EXT) ./cmd/plugins/export
	go build -o $(BIN_DIR)/plugins/ma/mail-0.19.1-$(GOOS)-$(GOARCH)$(EXT) ./cmd/plugins/mail
	go build -o $(BIN_DIR)/plugins/le/legal-0.4.1-$(GOOS)-$(GOARCH)$(EXT) ./cmd/plugins/legal
	go build -o $(BIN_DIR)/plugins/ft/ftss-0.3.0-$(GOOS)-$(GOARCH)$(EXT) ./cmd/plugins/ftss
	go build -o $(BIN_DIR)/plugins/ll/llm-0.2.1-$(GOOS)-$(GOARCH)$(EXT) ./cmd/plugins/llm
	go build -o $(BIN_DIR)/plugins/ag/agent-0.1.2-$(GOOS)-$(GOARCH)$(EXT) ./cmd/plugins/agent

# llama.cpp (llama-server) zum Einbetten in das Plugin llm laden – nur für $(GOOS)-$(GOARCH).
llama:
	tools/fetch-llama.sh $(GOOS) $(GOARCH)

# Tectonic (LaTeX → PDF) zum Einbetten in das Plugin template laden (mit Wiederholungen).
tectonic:
	GOOS=$(GOOS) GOARCH=$(GOARCH) tools/fetch-tectonic.sh $(GOOS) $(GOARCH)

# App und File Explorer aus coremesh-pwa (scripts/build.sh) in den Export übernehmen;
# die Pakete liegen im Repository, damit build ohne Rust auskommt.
PWA_DIR ?= ../coremesh-pwa
pwa-bundle:
	$(PWA_DIR)/scripts/build.sh
	cp $(PWA_DIR)/build/app.zip $(PWA_DIR)/build/explorer.zip $(PWA_DIR)/build/vorgang.zip $(PWA_DIR)/build/mieter.zip $(PWA_DIR)/build/aushang.zip $(PWA_DIR)/build/melden.zip $(PWA_DIR)/build/ablesen.zip $(PWA_DIR)/build/uebergabe.zip cmd/plugins/export/internal/export/bundled/

test:
	go vet ./... && go test ./...

# Startet den Host des Kerns mit dessen configs und den configs dieses Repositories.
run: build
	cd ../coremesh && ./bin/host$(EXT) -config configs,../coremesh-erp/configs
