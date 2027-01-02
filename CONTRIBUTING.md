# Contributing to the IceRoot SDK for Go

First read the [general IceRoot rules](https://github.com/iceroot-network/.github/blob/prod/CONTRIBUTING.md): issues, titles, tests, review. This file adds the commands
of this repository. Open your pull request against `dev`.

**Security fault? Do not open an issue or a pull request.** See
[SECURITY.md](https://github.com/iceroot-network/.github/blob/prod/SECURITY.md).

## Set up

Go 1.26 or later.

## Format and lint

```sh
gofmt -w .          # write
gofmt -l .          # check: prints nothing when all is formatted
go vet ./...
```

## Before you open a pull request

Always:

```sh
test -z "$(gofmt -l .)" &&
go vet ./... &&
go mod verify &&
(cd internal/wasm && sha256sum -c SHA256SUMS) &&
CGO_ENABLED=0 go test -count=1 ./...
```

If it stops at the first line, run `gofmt -l .` to see the files.

**Also, if you change encoding, cryptography, `internal/wasm` or vectors:**

```sh
scripts/test-vectors.sh &&
scripts/test-cross-language.sh &&
python3 scripts/notice.py --check
```

These need Python 3, a checkout of `sdk-rust` beside this repository (or `SDK_RUST_DIR`) at the revision
in `internal/wasm/SOURCE`, Rust 1.98.0 with `wasm32-wasip1`, clang, llvm-ar and the WASI C headers
([docs/development.md](docs/development.md)). If you cannot set this up, open a draft pull request and
write `not run: no sdk-rust setup`. CI or a maintainer runs them.

For other changes you do not need them. CI runs them, and it also compares with the TypeScript SDK.

`go test` alone skips some tests; CI runs those. Build the embedded WebAssembly module only as
[docs/development.md](docs/development.md) says.

## Contributor License Agreement

Sign the IceRoot [Contributor License Agreement](https://github.com/iceroot-network/.github/blob/prod/CLA.md) once, on your first pull request, by commenting with the sentence the CLA check asks for. You keep your copyright. If you contribute for an employer, a client or a school, read
[this section of the general rules](https://github.com/iceroot-network/.github/blob/prod/CONTRIBUTING.md#contributor-license-agreement)
**before** you open the pull request.
