#!/usr/bin/env bash
# build-native.sh: from pinned commits and a Cargo.lock to the Go package with the .syso files of the
# IMBH store, for linux/amd64 and linux/arm64, plus checksums.
#
#   build-native.sh [amd64] [arm64]        (default: both)
#
# Needs: bash, git, curl, Rust (the pinned version, rustup), a C compiler and binutils for amd64,
# dpkg-deb and apt-get download for the arm64 cross tools, Go (to build bao). Everything it downloads
# lands in this directory (cargo/, work/, src/, arm64/); it installs nothing and needs no root.
# Whoever only builds the product does not run this: they download the result (see out/SHA256SUMS).
#
# Environment: MEDIUM_LOCK=<file>  run the heavy steps under flock <file> nice
#              JOBS=6              cargo jobs
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=pins.env
. "$here/pins.env"

export CARGO_HOME=$here/cargo
export RUSTUP_TOOLCHAIN=$RUST_TOOLCHAIN
export GOTOOLCHAIN=local GOPATH=$here/gopath GOCACHE=$here/gocache
export GOFLAGS=-mod=mod
jobs=${JOBS:-6}
work=${WORK:-$here/work}
out=${OUT:-$here/out}
mkdir -p "$work" "$out" "$here/src"
# bao writes Go files under work/; a module file of their own keeps them out of the repository's module (go vet ./...,
# golangci-lint, go test ./... would build them). Not part of the output: the tarball's bytes do not change.
printf 'module imbhwork\n' >| "$work/go.mod"

heavy() { if [ -n "${MEDIUM_LOCK:-}" ]; then flock "$MEDIUM_LOCK" nice -n 10 "$@"; else nice -n 10 "$@"; fi; }
die() { echo "build-native: $*" >&2; exit 1; }
step() { echo "== $*" >&2; }

archs=("$@")
[ ${#archs[@]} -gt 0 ] || archs=(amd64 arm64)

# ---- 1. sources at pinned commits -------------------------------------------------------------------
fetch() { # dir url commit
	local d=$1
	[ -d "$d/.git" ] || { mkdir -p "$(dirname "$d")" && git clone --quiet "$2" "$d"; }
	git -C "$d" cat-file -e "$3^{commit}" 2>/dev/null || git -C "$d" fetch --quiet origin
	git -C "$d" checkout --quiet --detach "$3"
	[ "$(git -C "$d" rev-parse HEAD)" = "$3" ] || die "$1 is not at $3"
}
step "sources"
# IMBH goes inside the shim's workspace folder (see shim/Cargo.toml), so the build does not depend on the tree's path.
imbh_src=$here/shim/vendor/imbh
fetch "$imbh_src" "$IMBH_URL" "$IMBH_COMMIT"
fetch "$here/src/bao" "$BAO_URL" "$BAO_COMMIT"

# The shim's Cargo.lock must be the one we reviewed; cargo --locked refuses to change it.
sha256_of() { sha256sum "$1" | cut -d' ' -f1; }
[ "$(sha256_of "$here/shim/Cargo.lock")" = "$SHIM_LOCK_SHA256" ] || die "shim/Cargo.lock differs from pins.env (SHIM_LOCK_SHA256)"

# ---- 2. bao ------------------------------------------------------------------------------------------
step "bao"
mkdir -p "$here/bin"
(cd "$here/src/bao" && go build -o "$here/bin/bao" ./cmd/bao)
bao=$here/bin/bao

# ---- 3. the cross tools for arm64 (Ubuntu's gcc-aarch64 packages, unpacked here; rust-std for the target)
arm=$here/arm64
cross_tools() {
	if [ ! -x "$arm/root/usr/bin/aarch64-linux-gnu-gcc" ] || [ ! -d "$arm/sysroot/lib/rustlib/aarch64-unknown-linux-gnu" ]; then
	step "arm64 cross tools"
	mkdir -p "$arm/debs" "$arm/root" "$arm/dl" "$arm/ex"
	(cd "$arm/debs" && apt-get download "${ARM_DEBS[@]}" >&2)
	# the archive drops old versions: when this fails, take the new ones, test, and update arm64-debs.sha256
	(cd "$arm/debs" && sha256sum -c --quiet "$here/arm64-debs.sha256") || die "the arm64 cross packages differ from arm64-debs.sha256"
	for d in "$arm"/debs/*.deb; do dpkg-deb -x "$d" "$arm/root"; done
	local tb=rust-std-$RUST_VERSION-aarch64-unknown-linux-gnu.tar.xz
	[ -f "$arm/dl/$tb" ] || curl -sSfL -o "$arm/dl/$tb" "https://static.rust-lang.org/dist/$tb"
	[ "$(sha256_of "$arm/dl/$tb")" = "$RUST_STD_ARM64_SHA256" ] || die "$tb: wrong checksum"
	tar -xJf "$arm/dl/$tb" -C "$arm/ex"
	# a sysroot made of links to the x86_64 toolchain plus the aarch64 standard library
	local t sr=$arm/sysroot
	t=$(rustc --print sysroot)
	rm -rf "$sr"; mkdir -p "$sr/lib/rustlib"
	for f in bin libexec share; do [ -e "$t/$f" ] && ln -sfn "$t/$f" "$sr/$f"; done
	for f in "$t"/lib/*; do [ "$(basename "$f")" = rustlib ] || ln -sfn "$f" "$sr/lib/$(basename "$f")"; done
	for f in "$t"/lib/rustlib/*; do ln -sfn "$f" "$sr/lib/rustlib/$(basename "$f")"; done
	cp -r "$arm"/ex/*/rust-std-aarch64-unknown-linux-gnu/lib/rustlib/aarch64-unknown-linux-gnu "$sr/lib/rustlib/"
	fi
	local t
	for t in gcc ar ranlib ld; do
		printf '#!/bin/sh\nLD_LIBRARY_PATH=%s/root/usr/lib/x86_64-linux-gnu exec %s/root/usr/bin/aarch64-linux-gnu-%s "$@"\n' \
			"$arm" "$arm" "$t" >| "$arm/$t-wrap"
		chmod +x "$arm/$t-wrap"
	done
}

# ---- 4. one architecture ------------------------------------------------------------------------------
# glibc_floor: bao lists the imports that have no version at or below the cap ("stay unversioned"); the newest of
# them is what the target glibc must at least be. It is written to out/native/GLIBC_MIN-<arch> (the dependency of
# the package) and the build fails when it is newer than MIN_GLIBC of pins.env (a new Rust or C library asking for more).
glibc_floor() {
	local arch=$1 txt=$2 floor
	floor=$(grep -o '@GLIBC_[0-9.]*' "$txt" | sed 's/@GLIBC_//' | sort -uV | tail -1 || true)
	floor=${floor:-2.17}
	echo "glibc_floor $arch: $floor (allowed: $MIN_GLIBC)"
	mkdir -p "$out/native"
	echo "$floor" >| "$out/native/GLIBC_MIN-$arch"
	if [ "$(printf '%s\n%s\n' "$floor" "$MIN_GLIBC" | sort -V | tail -1)" != "$MIN_GLIBC" ]; then
		echo "build-native: $arch needs glibc $floor, more than the $MIN_GLIBC the package states (pins.env MIN_GLIBC)" >&2
		exit 1
	fi
}

build_arch() {
	local arch=$1 target ldcmd gcclib sysroot gccwrap
	local tdir=$work/target-$arch
	# Paths of this checkout and of the cargo cache are mapped to fixed names, so the result does not depend on where the
	# tree is (a developer's folder or a CI runner's): rustc and the C compiler bake them into panic and debug strings.
	local cflags="-falign-functions=32 -ffile-prefix-map=$here=/imbh"
	# -Zmerge-functions=disabled and 32-byte function alignment: Go's linker allows at most 255 function
	# symbols per 4 KiB; sqlparser has hundreds of 3-byte functions (see bao-findings.md, finding 3).
	local rflags="-Zmerge-functions=disabled -C llvm-args=-align-all-functions=5 --remap-path-prefix=$here=/imbh --remap-path-prefix=$CARGO_HOME=/cargo"
	case $arch in
	amd64)
		target=x86_64-unknown-linux-gnu
		ldcmd=(ld)
		gcclib=$(dirname "$(gcc -print-libgcc-file-name)")
		sysroot=/
		;;
	arm64)
		cross_tools
		target=aarch64-unknown-linux-gnu
		ldcmd=("$arm/ld-wrap")
		gcclib=$arm/root/usr/lib/gcc-cross/aarch64-linux-gnu/13
		sysroot=$arm/root/usr/aarch64-linux-gnu
		gccwrap=$arm/gcc-wrap
		rflags="$rflags -C linker=$gccwrap"
		export CC_aarch64_unknown_linux_gnu=$gccwrap AR_aarch64_unknown_linux_gnu=$arm/ar-wrap
		export CARGO_TARGET_AARCH64_UNKNOWN_LINUX_GNU_LINKER=$gccwrap
		# gcc-cross finds the cross headers itself; the sysroot of rustc holds the aarch64 standard library
		rflags="$rflags --sysroot $arm/sysroot"
		;;
	*) die "unknown architecture $arch" ;;
	esac

	step "$arch: cargo build"
	export RUSTC_BOOTSTRAP=1 RUSTFLAGS="$rflags" CFLAGS="$cflags" CARGO_TARGET_DIR=$tdir IMBH_COMMIT=$IMBH_COMMIT IMBH_VERSION=$IMBH_VERSION
	export "CFLAGS_${target//-/_}=$cflags"
	(cd "$here/shim" && cargo fetch --locked --target "$target" >&2 &&
		heavy cargo build --release --locked --offline -j "$jobs" --target "$target")
	local lib=$tdir/$target/release/libimbhbao.a
	[ -f "$lib" ] || die "$lib was not built"

	step "$arch: merge sections"
	local comb=$work/combined-$arch.o
	heavy "${ldcmd[@]}" -r -T "$here/merge.ld" -o "$comb" --whole-archive "$lib" --no-whole-archive \
		--start-group "$gcclib/libgcc_eh.a" "$gcclib/libgcc.a" --end-group

	step "$arch: bao translate"
	local o=$work/native-$arch
	rm -rf "$o"
	heavy "$bao" translate -v -target "linux/$arch" -sysroot "$sysroot" -bindings "$here/shim/signatures.json" \
		-package native -linux-max-symbol-version "$MAX_GLIBC" -report "$work/bao-report-$arch.json" -o "$o" "$comb" 2>&1 \
		| tee "$work/bao-translate-$arch.txt"
	glibc_floor "$arch" "$work/bao-translate-$arch.txt"

	step "$arch: check the bootstrap hook"
	check_hooks "$o" "$arch"

	# collect into one package for both architectures: the files are named by architecture where they differ
	mkdir -p "$out/native"
	local f b
	for f in "$o"/*; do
		b=$(basename "$f")
		case $b in
		go.mod) ;;
		bao-*.json) cp -f "$f" "$out/native/${b%.json}-$arch.json" ;;
		*)
			if [ -e "$out/native/$b" ] && ! cmp -s "$f" "$out/native/$b"; then die "file $b differs between architectures"; fi
			cp -f "$f" "$out/native/$b"
			;;
		esac
	done
}

# bao v0.0.10 chooses the _cgo_init slot by build constraint (bao JOURNAL 2026-12-17): without cgo the
# bao_bootstrap_hooks_nocgo_linux_<arch>.s file defines plain NOPTR DATA slots, so there is nothing to patch
# (until v0.0.9 the DUPOK slots lost to the runtime's _cgo_init under Go 1.27 and this script removed DUPOK).
# The step only checks the output: the nocgo file must exist and hold no DUPOK slot. The cgo files keep DUPOK
# for Go before 1.27 and have no effect here, because the store program is built with CGO_ENABLED=0.
check_hooks() {
	local o=$1 f
	f=$o/bao_bootstrap_hooks_nocgo_linux_$2.s
	[ -e "$f" ] || die "check_hooks: no $f: bao changed its output"
	grep -q 'GLOBL	_cgo_init(SB), NOPTR' "$f" || die "check_hooks: $f has no plain NOPTR _cgo_init slot"
	! grep -q DUPOK "$f" || die "check_hooks: DUPOK in $f"
	echo "hooks ok: $f" >&2
}

for a in "${archs[@]}"; do build_arch "$a"; done

# ---- 5. module file, licences, checksums -----------------------------------------------------------------
printf 'module imbhnative\n\ngo 1.26.0\n' >| "$out/native/go.mod"
# the notices of the Rust crates (IMBH's own list, a superset of what is linked) travel with the files
cp "$imbh_src/THIRD-PARTY-NOTICES.txt" "$out/native/THIRD-PARTY-NOTICES-IMBH.txt"
cp "$imbh_src/LICENSE" "$out/native/LICENSE-IMBH.txt"
step "checksums"
(
	cd "$out/native"
	find . -type f ! -name SHA256SUMS | LC_ALL=C sort | xargs sha256sum >| SHA256SUMS
)
(cd "$out" && tar --sort=name --mtime='2026-01-01 00:00:00' --owner=0 --group=0 --numeric-owner -cf - native | xz -9e -T1 >| imbh-native.tar.xz && sha256sum imbh-native.tar.xz >| imbh-native.tar.xz.sha256)
ls -la "$out/native"/*.syso "$out"/imbh-native.tar.xz >&2
echo "build-native: the tarball's checksum is below. The tree holds it in packaging/imbh/native.sha256 (make native checks it);" >&2
echo "              a new build changes that file, and pins.env if the sources changed, in the same commit:" >&2
cat "$out/imbh-native.tar.xz.sha256" >&2
