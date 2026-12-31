# SPDX-License-Identifier: Apache-2.0

SHELL    := /bin/bash
WEBROOT  := frontends/web

include env.mk.inc

.PHONY: check-go-vendor

GO_LDFLAGS := $(GO_VERSION_LDFLAGS)
GO_RUN := go run -mod=vendor -ldflags "$(GO_LDFLAGS)"

catch:
	@echo "Choose a make target."
envinit:
	curl -sfL https://raw.githubusercontent.com/golangci/golangci-lint/v2.15.0/install.sh | sh -s -- -b $(shell go env GOPATH)/bin v2.15.0
	go install github.com/vektra/mockery/v2@v2.53.5
	go install github.com/matryer/moq@v0.6.0
	go install golang.org/x/tools/cmd/goimports@latest
	$(MAKE) gomobileinit
gomobileinit:
	# TODO: replace with go install golang.org/x/mobile/cmd/gomobile@latest once https://github.com/golang/mobile/pull/105 is merged.
	git clone -b bitbox-20260215 https://github.com/BitBoxSwiss/mobile.git /tmp/mobile && cd /tmp/mobile/cmd/gomobile && go install .
	gomobile init
servewallet:
	$(GO_RUN) ./cmd/servewallet
servewallet-mainnet:
	$(GO_RUN) ./cmd/servewallet -mainnet
servewallet-regtest:
	rm -f appfolder.dev/cache/headers-rbtc.bin && rm -rf appfolder.dev/cache/account-*rbtc* && $(GO_RUN) ./cmd/servewallet -regtest
servewallet-prodservers:
	$(GO_RUN) ./cmd/servewallet -devservers=false
servewallet-mainnet-prodservers:
	$(GO_RUN) ./cmd/servewallet -mainnet -devservers=false
servewallet-simulator:
	$(GO_RUN) ./cmd/servewallet -simulator=true
# These config paths are absent after clearing build/, so host npm settings are ignored.
buildweb: export NPM_CONFIG_USERCONFIG := $(abspath $(WEBROOT)/build/.npmrc)
buildweb: export NPM_CONFIG_GLOBALCONFIG := $(abspath $(WEBROOT)/build/global.npmrc)
buildweb:
	rm -rf ${WEBROOT}/build
	node --version
	npm --version
	cd ${WEBROOT} && npm ci --ignore-scripts
	cd ${WEBROOT} && npm run check-licenses
	cd ${WEBROOT} && npm run generate-licenses && git diff --exit-code -- public/licenses-npm.json
	cd ${WEBROOT} && npm run build
	# All app packages must omit the development widget pages.
	test ! -e ${WEBROOT}/build/btcdirect && test ! -e ${WEBROOT}/build/bitrefill
webdev:
	cd ${WEBROOT} && $(MAKE) dev
weblint:
	cd ${WEBROOT} && $(MAKE) lint
webfix:
	cd ${WEBROOT} && $(MAKE) fix
webtest:
	cd ${WEBROOT} && $(MAKE) jstest
webtestwatch:
	cd ${WEBROOT} && $(MAKE) jstest-watch
webserve:
	cd ${WEBROOT} && $(MAKE) serve
webe2etest:
	cd ${WEBROOT} && $(MAKE) test-e2e
qt-linux-bin: check-go-vendor # build only the executable, skip deb/rpm/AppImage packaging
	$(MAKE) buildweb
	cd frontends/qt && $(MAKE) linux-bin
qt-linux: check-go-vendor # run inside dockerdev
	$(MAKE) buildweb
	cd frontends/qt && $(MAKE) linux
qt-osx: check-go-vendor # run on OSX.
	$(MAKE) buildweb
	cd frontends/qt && $(MAKE) osx
	$(MAKE) osx-sec-check
.PHONY: qt-windows windows-check-toolchain
# CI opts into NSIS packaging; local builds only need the archive toolchain.
# exec makes Bash launch PowerShell, avoiding 32-bit Make's filesystem redirection.
qt-windows:
	exec powershell.exe -NoProfile -ExecutionPolicy RemoteSigned -File frontends/qt/windows-archive.ps1 $(if $(filter 1,$(WINDOWS_INSTALLER)),-Installer)
windows-check-toolchain:
	exec powershell.exe -NoProfile -ExecutionPolicy RemoteSigned -File frontends/qt/windows-archive.ps1 -CheckOnly
android:
	cd frontends/android && ${MAKE} apk-debug
# Create signed .apk and .aab.
android-assemble-release:
	cd frontends/android && ${MAKE} assemble-release
ios:
	cd frontends/ios && ${MAKE} build
iostest:
	cd frontends/ios && ${MAKE} iostest
osx-sec-check:
	@echo "Checking build output"
	./scripts/osx-build-check.sh
osx-create-dmg:
	@echo "Creating DMG installer"
	./scripts/osx-create-dmg.sh
ci:
	./scripts/ci.sh
clean:
	rm -rf ${WEBROOT}/build
	cd frontends/qt && $(MAKE) clean
	cd frontends/android && $(MAKE) clean
	cd backend/mobileserver && $(MAKE) clean

# The container image only supports amd64 bercause of "thyrlian/android-sdk"
# that downloads amd64 specific binaries
dockerinit:
	./scripts/container.sh build --platform linux/amd64 --pull -t shiftcrypto/bitbox-wallet-app:$(shell cat .containerversion) .
dockerdev:
	./scripts/dockerdev.sh
go-vendor:
	go mod vendor
check-go-vendor:
	bash ./scripts/check-go-vendor.sh
update-bitbox02-api-go:
	./scripts/update-bitbox02-api-go.sh
update-btc-checkpoints:
	go run cmd/playground/update_btc_checkpoints/main.go
licenses:
	cd ${WEBROOT} && $(MAKE) licenses
	go run scripts/generate-licenses.go \
		-output frontends/web/public/licenses-go.json \
		./cmd/servewallet
