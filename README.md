# BitBoxApp

![BitBoxApp Screenshot](./docs/assets/app-screen.png)

This repo contains the source code for the BitBoxApp and related tools.

Contributions are very welcome.
Please see the [contribution guidelines](CONTRIBUTING.md).

## Tech stack

The wallet UI is a [React](https://reactjs.org/) single page webapp. It sources its data from the
backend written in Go.

The Desktop app is a C++ Qt program containing only a `WebEngineView`, displaying the UI.

Static assets are sourced from a Qt rcc file, and the dynamic data is bridged from Go with
WebChannels.

The Go library is compiled as a C library which exposes two functions only: one to set up the
bridge, and one to invoke calls in the backend.

Similarly to the Desktop variant, the Go library can be compiled and added to an Android Studio /
XCode project.

## Directories (subject to change)

- `cmd/`: Go projects which generate binaries are here.
- `cmd/servewallet/`: a development aid which serves the static web ui and the http api it talks
  to. See below.
- `vendor/`: Go dependencies, created by `make go-vendor` based on Go modules.
- `backend/coins/btc/electrum/`: A json rpc client library, talking to Electrum servers.
- `backend/devices/{bitbox,bitbox02}/`: Library to detect and talk to BitBoxes. High level API access.
- `backend/coins/btc/`: Local HD wallet, sourcing blockchain index from an arbitrary
  backend. Manages addresses, outputs, tx creation, and everything else that a wallet needs to do.
- `backend/`: The library that ties it all together. Uses the above packages to create a wallet
  talking Electrum using the BitBox for signing, and serve a high level HTTP API to control it.
- `frontends/qt/`: the C++/Qt app which builds the wallet app for the desktop.
- `frontends/android/`: Android target
- `frontends/web/`: home of the React UI.

## Set up the development environment

The below instructions assume a unix environment.

### Requirements

To build the app or run the development workflow, the following dependencies need to be installed:

- [Go](https://golang.org/doc/install) version 1.26.10
- [Node.js](https://nodejs.org/) version 26.x (at least 26.15.1)
- [NPM](https://docs.npmjs.com/about-npm-versions) version 11.x (bundled with Node 26.x)
- [Qt](https://www.qt.io) version 6.8.2
  - install Qt for your platform, including the WebEngine component

## Build the BitBoxApp

Clone this repository using `git clone --recursive`.

Please consult [docs/BUILD.md](./docs/BUILD.md) for platform specific instructions and further information.

## I18N translation workflow

Please consult [docs/i18n.md](./docs/i18n.md).

## Electrum server backend

The servers used are configurable in the app settings. Currently, when running the app in devmode
(`make servewallet`), the config is ignored and servers on Shift's devserver are used. The
hosts/ports/certs of those are currently hardcoded.

Currently, [Electrs](https://github.com/romanz/electrs) and
[ElectrumX](https://github.com/spesmilo/electrumx/) are the recommended ways to connect your own
full node.

## Development workflow

### Local development

Run `make envinit` to fetch golangci-lint and some other devtools.

Before the first use of `make webdev`, and after any change to the frontend dependencies, run
`make buildweb` to install the web dev dependencies.

Then run `make servewallet` (backend) and `make webdev` (frontend dev server) in separate
terminals.

#### Local development with BB02 simulator

The app can be used together with a [BB02 simulator](https://github.com/BitBoxSwiss/bitbox02-firmware/tree/master/test/simulator).

In order to do so:

* Build the simulator (checkout https://github.com/BitBoxSwiss/bitbox02-firmware/, then from the root repo run `make dockerdev` followed by `make simulator`)

* Execute the simulator.

  * Use `--port` if you want it to listen to a custom port (default is 15423)

  * Set the environment variable `FAKE_MEMORY_FILEPATH` to a filepath if you want the simulator to write to file rather than in memory. This allows to re-use the same seed across different executions.

* Launch the BBApp in simulator mode by providing a custom flag `--simulator`.


If the simulator is listening on a custom port, `--simulatorPort=<port>` must also be provided.

Note: the simulator is currently only supported in the servewallet and in the Qt app and only when the app runs in testnet mode.

#### Watch and build the UI

Run `make webdev` to develop the UI inside a web browser (for quick development, automatic rebuilds
and devtools). This serves the UI on [localhost:8080](http://localhost:8080). Changes to the web
code in `frontends/web/src` are automatically detected and rebuilt.

#### Run the UI in production mode

Run `make webserve` to build and serve the production version of the UI in a web browser.
This can be useful for testing production-specific behavior without building the native app.

In a separate terminal, run `make servewallet-prodservers` (testnet) or
`make servewallet-mainnet-prodservers` (mainnet) to start the backend using production servers.

Unlike `make webdev`, changes to the web code are not automatically detected and rebuilt.

#### BitBox02 simulator tests

On Linux amd64, build the BitBox02 multi simulator in the firmware repository.
From the wallet app root, point the tests at the executable using an absolute path.

```sh
export SIMULATOR="$PWD/../bitbox02-firmware/test/simulator/target/release/simulator"
go test -mod=vendor -tags=bitbox02_simulator ./backend/devices/bitbox02 -count=1 -run '^TestSimulator'
```

The tests start the simulator themselves. They use ports 15423 and 15424 and
use simulator v2's [accept and reject actions](https://github.com/BitBoxSwiss/bitbox02-firmware/tree/master/test/simulator#client-actions)
in tickless mode. The Go tests start with the unlocked test wallet. Playwright
starts unseeded for wallet setup. Both drivers accept prompts by default.
Call `rejectNext()` before an operation to cancel its next cancellable prompt,
or `rejectNext("total_fee")` to cancel only at the fee confirmation.
Simulator v1 always accepts prompts. Leave `SIMULATOR` unset to run the
Go tests against all releases pinned in `backend/devices/bitbox02/testdata/simulators.json`.

To use the same binary for the [Playwright tests](frontends/web/tests/README.md),
run `SIMULATOR_PATH="$SIMULATOR" make webe2etest`.

#### UI testing

The frontend tests are run using [vitest](https://vitest.dev/) and [@testing-library/react](https://testing-library.com/).

To run all test suites, execute `make webtest`.

#### E2E testing

Playwright is used to perform automatic test on some use cases on the webdev version.

Tests are located under [`frontends/web/tests`](/frontends/web/tests) and can be run with

`make webe2etest`

More info can be found [here](/frontends/web/tests/README.md)
Appium is used to perform automatic test on Android emulators.
The test runs automatically on PRs and push to master in the Github CI.

`make mobilee2etest` can be used to launch the tests; however, when ran locally, this requires an Android emulator
to be already running. In CI, the emulator is automatically spawned from a Github Action.

#### Run the HTTP API

Run `make servewallet` to compile the code and run `servewallet`. `servewallet` is a devtool which
serves the HTTP API. Changes to the backend code are *not* automatically detected, so you need to
restart the server after changes.

#### Go dependencies

Go dependencies are managed by `go mod`, and vendored using `make go-vendor`. The deps are vendored
so that

- offline builds work
- dependency diffs are easier to inspect
- less reliance on remote systems
- because `gomobile bind` does not support Go modules yet

#### NPM dependencies

All dependencies are locked in `package-lock.json` so that subsequent installs and different installations get the exact same dependency tree. To run any of the following npm commands run `cd frontends/web` first.

**Note:** Some devDependencies in `package.json` are specified with a semver range operator i.e. `"typescript": "^4.4.2"`. The main reason is that those dependencies can be **updated** anytime within the range by running `npm update`.

Check **outdated** dependencies: `npm outdated`.

**Update a specific dependency** with a fixed semver `npm install modulename@specificversion --save-exact`, and with `--save-dev` for devDependencies.

Production dependencies must have approved licenses. See
[Frontend dependency licenses](./docs/dependency-licenses.md) for the check and how to resolve failures.

The `make buildweb` target checks npm dependencies for approved licenses and regenerates license-npm.json. If dependencies have changed, commit the updated license-npm.json alongside package-lock.json.

#### Qt WebEngine Debugging

Set the following environment variable to debug the Qt WebEngine with Chrome developer tools,
use a port_number of your choice, launch the following command and go to `http://localhost:<port_number>`.

```
QTWEBENGINE_REMOTE_DEBUGGING=<port_number> ./frontends/qt/build/osx/BitBox.app/Contents/MacOS/BitBox
```

Or on Windows using PowerShell

```
$env:QTWEBENGINE_REMOTE_DEBUGGING=<port_number>
Start-Process .\BitBox.exe
```

see also https://doc.qt.io/qt-6/qtwebengine-debugging.html

### CI

Run `make ci` to run all static analysis tools and tests.

### Build the UI

To statically compile the UI, run `make buildweb` again, which compiles the web ui into a compact
bundle.

## Develop using a remote VM

You can run the full development environment on a remote VM and forward the ports to your local
machine. This is useful for agentic coding workflows (e.g. with Claude Code) where all code
execution happens in an isolated VM, keeping your local machine clean and safe.

### Prerequisites

- SSH access to the VM (configured in `~/.ssh/config`)
- [tmux](https://github.com/tmux/tmux) installed on the VM
- The repository cloned on the VM with `make envinit` completed

### Setup

```
cp scripts/dev_vm.conf.example scripts/dev_vm.conf
```

Edit `scripts/dev_vm.conf` with your VM's SSH host and the path to the repo on the VM.

### Usage

```
./scripts/dev_vm.sh            # Start webdev + servewallet on VM, open SSH tunnel
./scripts/dev_vm.sh logs       # Attach to tmux session on VM (Ctrl-b d to detach)
./scripts/dev_vm.sh stop       # Stop everything
```

The frontend is available at [localhost:8080](http://localhost:8080) on your local machine.

## Develop using Docker

The Dockerfile provides a Ubuntu container with the whole environment preconfigured. To set it up,
run `make dockerinit`, which builds the Docker image (this takes a while).

After that, `make dockerdev` enters the container (a shell inside an Ubuntu virtual machine), where
you can perform the same steps as in the previous section (`make servewallet` and `make
webdev`).

Before the first use of `make webdev`, you also need to run `make buildweb`, to install the dev
dependencies.

Running `make dockerdev` multiple times shares the same container. You can edit the code
in your usual editor in the host and compile inside the container.

To execute `make servewallet` and `make webdev` insider the container, but from the host, use this:

`$ ./scripts/docker_exec.sh servewallet/webdev`

## Testnet coins

In development mode, any password entered derives a unique testnet wallet.

Get Bitcoin Testnet coins here: https://coinfaucet.eu/en/btc-testnet/

Get Litecoin Testnet coins here: https://tltc.bitaps.com/

Get Ethereum Sepolia coins here: https://faucet.sepolia.dev/

In case any of the Ethereum faucets are not working, you can try others from here: https://faucetlink.to (some require account creation)
