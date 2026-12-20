# The mruby build for WebAssembly (WASI), with Debian's clang and wasi-libc.
# Run by container-build.sh, in a copy of this directory.
T = File.dirname(File.expand_path(__FILE__))
MRuby::Build.new do |conf|
  conf.toolchain :gcc
  conf.gem core: "mruby-bin-mrbc"
end
MRuby::CrossBuild.new("wasi") do |conf|
  conf.toolchain :clang
  conf.ports :posix
  f = %W[--target=wasm32-wasi -Os -mllvm -wasm-enable-sjlj
         -D_WASI_EMULATED_SIGNAL -D_WASI_EMULATED_PROCESS_CLOCKS -D_WASI_EMULATED_GETPID -D_WASI_EMULATED_MMAN
         -DMRB_UTF8_STRING -DMRB_INT64 -DMRB_NO_BOXING -DMRB_STR_LENGTH_MAX=0 -DMRB_ARY_LENGTH_MAX=0
         -I#{T}/inc -include #{T}/wasi_stubs.h]
  conf.cc.flags << f
  conf.linker.flags << %w[--target=wasm32-wasi -Wl,-z,stack-size=4194304 -Wl,--initial-memory=16777216]
  conf.linker.libraries.concat %w[setjmp wasi-emulated-signal wasi-emulated-process-clocks wasi-emulated-getpid wasi-emulated-mman]
  conf.exts.executable = ".wasm"
  conf.gem "#{T}/gem/mruby-host"
  conf.gem "#{T}/gem/mruby-patmatch"
  %w[mruby-compiler mruby-eval mruby-metaprog mruby-method mruby-binding mruby-proc-binding
     mruby-compar-ext mruby-enum-ext mruby-string-ext mruby-numeric-ext mruby-array-ext mruby-hash-ext
     mruby-range-ext mruby-proc-ext mruby-symbol-ext mruby-object-ext mruby-kernel-ext mruby-class-ext
     mruby-toplevel-ext mruby-regexp mruby-set mruby-fiber mruby-enumerator mruby-enum-lazy mruby-enum-chain
     mruby-catch mruby-struct mruby-math mruby-sprintf mruby-time mruby-strftime mruby-bigint mruby-rational
     mruby-complex mruby-pack mruby-random mruby-data mruby-error mruby-exit mruby-objectspace
     mruby-encoding mruby-string-bitops mruby-errno mruby-io mruby-dir mruby-env].each { |g| conf.gem core: g }
end
