# Licences of what the store program contains

Every licence here lets us ship the binary in a package (and the product is open source). None needs
us to publish our own code. Notices must travel with the package: the files named in the last section.

## Rust crates (292 linked into the static library; the full list with versions is in `licenses-rust.txt`)

| Licence (as the crate says it) | Crates |
|---|---|
| MIT OR Apache-2.0 (written as OR, `/` or in another order) | 133 |
| Apache-2.0 (with our own shim crate `imbhbao`) | 65 |
| MIT | 46 |
| Unicode-3.0 (tables of the `icu_*` family) | 18 |
| Unlicense OR MIT, Unlicense/MIT | 9 |
| Zlib (`foldhash` x2, `zlib-rs`) | 3 |
| BSD-3-Clause (`alloc-no-stdlib`, `alloc-stdlib`, `snap`) | 3 |
| BSD-2-Clause OR Apache-2.0 OR MIT | 2 |
| Apache-2.0 WITH LLVM-exception OR Apache-2.0 OR MIT | 2 |
| BSD-3-Clause AND MIT (`brotli`), BSD-3-Clause/MIT (`brotli-decompressor`) | 2 |
| Apache-2.0 AND MIT (`arrow-array`) | 1 |
| CC0-1.0 (`tiny-keccak`) | 1 |
| BSL-1.0 (`xxhash-rust`); Apache-2.0 OR BSL-1.0 (`ryu`) | 2 |
| zlib-acknowledgement OR MIT (`fastdivide`: we take MIT) | 1 |
| Apache-2.0 / MIT / MPL-2.0 (`htmlescape`: we take MIT or Apache) | 1 |
| Apache-2.0 OR GPL-2.0-only (`self_cell`: we take Apache-2.0) | 1 |

Things to know:

- No crate is only GPL, LGPL, AGPL or MPL: the three with such a name in the list are `OR` choices, and we take
  the permissive side. `deny.toml` of IMBH enforces the same for IMBH's own crates.
- IMBH's own THIRD-PARTY-NOTICES file (which the package ships) is a superset made across IMBH's whole workspace. It
  lists one crate that is only MPL-2.0, `vrl` 0.34.0, which is **not** one of the 292 crates of the static library and
  is not in the program (no path of it in the binary). Our own shim crate `imbhbao` (`packaging/imbh/shim/`, in Git)
  sets `license = "Apache-2.0"` in its Cargo.toml; it had none until the shim source was recreated (2026-12-21).
- `zstd-sys` carries the C library zstd 1.5.7, compiled into the library (BSD-3-Clause, or GPL-2.0 by choice of the
  user: we take BSD-3-Clause). Its notice must travel with us.
- `libgcc` and `libgcc_eh` (static, for stack unwinding of Rust panics) are under GPL-3.0-or-later **with the GCC
  Runtime Library Exception**: linking them into a program under another licence is allowed. The notice goes along.
- glibc is not in the file: it is the system's (LGPL-2.1+), loaded dynamically. This is why the store program needs
  glibc 2.35 or newer on the machine (see trial.md).

## Go side (the store program and the bao package)

| Module | Licence |
|---|---|
| `google.golang.org/protobuf` | BSD-3-Clause |
| `go.opentelemetry.io/proto/otlp` | Apache-2.0 |
| `google.golang.org/grpc`, `google.golang.org/genproto/...` (pulled in by otlp; only types are used) | Apache-2.0 |
| `github.com/grpc-ecosystem/grpc-gateway/v2` (same) | BSD-3-Clause |
| `golang.org/x/net`, `x/sys`, `x/text` | BSD-3-Clause |
| the Go runtime and standard library | BSD-3-Clause |

## What bao puts into its generated package (in `native/`)

| File | Licence | Content |
|---|---|---|
| `LICENSE-PUREGO.txt` | Apache-2.0 | the fake-cgo start-up code adapted from purego 0.11.3 (Ebitengine) |
| `LICENSE-GO.txt` | BSD-3-Clause | Go-authors files that the start-up code was derived from |
| `NOTICE-BAO-BOOTSTRAP.txt` | Apache-2.0 | bao's own note of what it changed |
| `bao-*.json`, `*.syso`, `*.go`, `*.s` | bao's output | contains the Rust code above |

bao itself and IMBH are the user's own projects (Apache-2.0).

## What must go into the package

`THIRD-PARTY-NOTICES.txt` of IMBH (it lists the Rust crates with their licence texts) and the three files in the
table above, installed under `/usr/share/doc/wei-logd/`. The list for the Go modules comes from the
product's usual notice generation.
