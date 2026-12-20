# ruby>=3.0
def kw(a, b = 2, *rest, c:, d: 4, **opts, &blk)
  [a, b, rest, c, d, opts, blk ? blk.call : nil]
end
t { kw(1, c: 3) }
t { kw(1, 2, 3, 4, c: 5, e: 6) { :blk } }
t { kw(1) }
t { kw(c: 1) }
t { kw(1, c: 1, **{ d: 9, z: 1 }) }
t { kw(*[1, 2], **{ c: 3 }) }
def opt(a, b = a * 2, c = b + 1) = [a, b, c]
t { opt(1) }
t { opt(1, 5) }
t { opt(1, 5, 9) }
t { opt }
t { opt(1, 2, 3, 4) }
def splat(*a, **k) = [a, k]
t { splat(1, a: 2) }
t { splat({ a: 1 }) }
t { splat(**{}) }
t { splat(*[]) }
t { splat([1, 2]) }
def hashlast(a, h) = [a, h]
t { hashlast(1, x: 2) }
t { hashlast(1, { x: 2 }) }
def blockarg(&b) = b
t { blockarg.nil? }
t { blockarg { 1 }.call }
t { blockarg { |a, b| [a, b] }.call(1) }
t { blockarg { |a, b| [a, b] }.call([1, 2]) }
t { blockarg { |a, (b, c)| [a, b, c] }.call(1, [2, 3]) }
t { blockarg { |*a| a }.call(1, 2) }
t { blockarg { |a, k: 1| [a, k] }.call(1, k: 2) }
t { blockarg { |a| a }.arity }
t { blockarg { |a, b| a }.arity }
t { blockarg { |*a| a }.arity }
t { proc { |a, b| }.arity }
t { lambda { |a, b| }.arity }
t { lambda { |a, b = 1| }.arity }
t { lambda { |a| a }.lambda? }
t { proc { |a| a }.lambda? }
t { lambda { |a| a }.call(1, 2) }
t { proc { |a| a }.call(1, 2) }
t { proc { |a, b| [a, b] }.call(1) }
t { proc { |a, b| [a, b] }.call([1, 2]) }
t { l = ->(x) { x * 2 }; l.(3) }
t { l = ->(x) { x * 2 }; l[3] }
t { l = ->(x, y) { x + y }; l.curry[1][2] }
t { (->(x) { x + 1 } >> ->(x) { x * 2 }).call(3) }
t { (->(x) { x + 1 } << ->(x) { x * 2 }).call(3) }
t { :upcase.to_proc.call("a") }
t { %w[a b].map(&:upcase) }
t { [1, 2].map(&10.method(:+)) }
t { [[1, 2]].map { |a, b| a + b } }
t { [[1, 2]].map { |(a, b)| a + b } }
t { [[1, 2]].each_with_index.map { |(a, b), i| a + b + i } }
t { [1, 2, 3].map { _1 * 2 } }
t { [[1, 2]].map { _1 + _2 } }
t { [1, 2, 3].each_with_index.map { _1 * _2 } }
t { def yielder; yield 1, 2; end; yielder { |a| a } }
t { def yielder2; yield [1, 2]; end; yielder2 { |a, b| [a, b] } }
t { def yielder3; yield; end; yielder3 { |a| a } }
t { def blk_given; block_given?; end; [blk_given, blk_given {}] }
t { def ret_multi; return 1, 2; end; ret_multi }
t { def implicit; 5; end; implicit }
t { def early(x); return :neg if x < 0; :pos; end; [early(-1), early(1)] }
t { x = 5; [1, 2].each { |x| }; x }
t { x = 5; [1, 2].each { |i; x| x = i }; x }
t { y = 0; 3.times { y += 1 }; y }
t { z = [1, 2, 3].each_with_object([]) { |i, m| m << i * 2 }; z }
t { i = 0; i += 1 while i < 5; i }
t { i = 10; i -= 1 until i < 5; i }
t { i = 0; begin; i += 1; end while i < 0; i }
t { r = []; for i in 1..3 do r << i end; r }
t { r = []; for a, b in [[1, 2], [3, 4]] do r << a + b end; r }
t { r = []; 1.step(10, 4) { |i| r << i }; r }
t { r = []; loop { r << 1; break if r.size > 2 }; r }
t { r = loop { break 42 }; r }
t { r = [1, 2, 3].each { |x| break x * 10 if x == 2 }; r }
t { r = []; [1, 2, 3, 4].each { |x| next if x.odd?; r << x }; r }
t { r = []; (1..3).each { |i| (1..3).each { |j| next if j == 2; r << [i, j] } }; r.size }
t { e = [1, 2, 3].each; [e.next, e.next, e.next] }
t { e = [1].each; e.next; e.next }
t { e = [1, 2].each; e.next; e.peek }
t { r = []; e = [1, 2].each; loop { r << e.next }; r }
t { catch(:done) { 10.times { |i| throw :done, i if i == 3 }; :never } }
t { catch { |tag| throw tag, 7 } }
t { throw :nope }
t { begin; 1 / 0; rescue ZeroDivisionError => e; e.class; end }
t { begin; Integer("x"); rescue ArgumentError, TypeError => e; e.class; end }
t { begin; raise "x"; rescue => e; [e.class, e.message]; end }
t { begin; raise ArgumentError; rescue => e; e.message; end }
t { begin; raise ArgumentError, "bad"; rescue => e; e.message; end }
t { begin; raise ArgumentError.new("bad"); rescue => e; e.message; end }
t { class MyErr < StandardError; def initialize(m = "dflt"); super; end; end; begin; raise MyErr; rescue => e; e.message; end }
t { class MyErr2 < StandardError; def message; "custom"; end; end; begin; raise MyErr2; rescue => e; e.message; end }
t { begin; raise Class.new(StandardError), "anon"; rescue => e; e.message; end }
t { begin; raise "a", cause: nil; rescue => e; e.cause; end }
t { begin; begin; raise "a"; ensure; $x = 1; end; rescue; $x; end }
t { r = []; begin; r << 1; raise "x"; rescue; r << 2; else; r << 3; ensure; r << 4; end; r }
t { r = []; begin; r << 1; rescue; r << 2; else; r << 3; ensure; r << 4; end; r }
t { def ens; return 1; ensure; $e = 2; end; [ens, $e] }
t { n = 0; begin; n += 1; raise "x" if n < 3; n; rescue; retry; end }
t { begin; raise Exception, "x"; rescue StandardError; 1; rescue Exception; 2; end }
t { begin; exit 3; rescue SystemExit => e; e.status; end }
t { begin; abort_msg = nil; raise Interrupt; rescue Interrupt => e; e.class; end }
t { begin; Float("x"); rescue => e; e.class.ancestors.include?(StandardError); end }
t { def m; yield; rescue LocalJumpError => e; e.class; end; m }
t { begin; [].fetch(1); rescue IndexError => e; e.class; end }
t { begin; { a: 1 }.fetch(:b); rescue KeyError => e; [e.class, e.key, e.receiver]; end }
t { begin; nil.foo; rescue NoMethodError => e; [e.class, e.name, e.receiver]; end }
t { begin; foo_undefined; rescue NameError => e; [e.class, e.name]; end }
t { begin; Object.const_get(:Nope); rescue NameError => e; [e.class, e.name]; end }
t { begin; "a" + 1; rescue TypeError => e; e.class; end }
t { begin; 1 + "a"; rescue TypeError => e; e.class; end }
t { begin; Integer([]); rescue TypeError => e; e.class; end }
t { begin; [1].first("x"); rescue TypeError => e; e.class; end }
t { begin; "abc".frozen_x; rescue NoMethodError => e; e.class; end }
t { begin; A_CONST = 1; Object.send(:remove_const, :A_CONST); defined?(A_CONST); end }
t { begin; raise StopIteration; rescue StopIteration => e; e.class.superclass; end }
t { begin; [1, 2].first(-1); rescue ArgumentError => e; e.class; end }
t { begin; def a1(x); end; a1; rescue ArgumentError => e; e.class; end }
t { begin; Comparable.instance_method(:foo); rescue NameError => e; e.class; end }
t { begin; 5.upto; rescue => e; e.class; end }
t { begin; loop { raise StopIteration }; :done; end }
t { begin; Struct.new(:a).new(1, 2); rescue ArgumentError => e; e.class; end }
t { begin; raise "x"; rescue => e; e.backtrace.class; end }
t { begin; raise "x"; rescue => e; e.full_message.class; end }
t { begin; raise "x"; rescue => e; e.inspect; end }
t { begin; raise ArgumentError; rescue => e; e.inspect; end }
t { begin; raise ArgumentError, "a b"; rescue => e; e.inspect; end }
t { e = RuntimeError.new("m"); [e.message, e.to_s, e.backtrace, e.cause] }
t { e = RuntimeError.new; e.message }
t { RuntimeError.new(5).message }
t { (raise "x" rescue "rescued") }
t { x = Integer("z") rescue -1; x }
t { exit_code = begin; 5; ensure; 6; end; exit_code }
t { defined?(foo) }
t { defined?(puts) }
t { defined?(String) }
t { defined?(@iv) }
t { defined?(yield) }
t { defined?(super) }
t { defined?(@@cv) }
t { defined?($gv) }
t { $gv = 1; defined?($gv) }
t { __method__.inspect }
t { def mm; __method__; end; mm }
t { [__FILE__.class, __LINE__.class, __dir__.class] }
t { self.to_s }
t { self.class }
t { self.inspect }
t { ObjectSpace.class }
t { binding.local_variable_defined?(:zzz) }
t { x = 1; binding.local_variable_get(:x) }
t { eval("1 + 2") }
t { x = 5; eval("x * 2") }
t { b = binding; b.local_variable_set(:q, 1); b.local_variable_get(:q) }
t { instance_eval { self.class } }
t { Object.new.instance_eval { @a = 1; @a } }
t { Object.new.instance_exec(2) { |x| x * 2 } }
t { String.class_eval { self } }
t { String.class_exec(1) { |x| x } }
t { Object.new.singleton_class.class }
t { o = Object.new; def o.hi; :hi; end; o.hi }
t { o = Object.new; o.define_singleton_method(:hi) { :hi2 }; o.hi }
t { o = Object.new; o.singleton_methods }
t { o = Object.new; def o.a; end; o.singleton_methods }
t { Object.new.methods.include?(:inspect) }
t { 5.respond_to?(:+) }
t { 5.respond_to?(:nope) }
t { 5.method(:+).call(3) }
t { 5.method(:+).arity }
t { 5.method(:+).owner }
t { [].method(:push).name }
t { 5.public_send(:+, 1) }
t { 5.send(:+, 1) }
t { 5.__send__(:+, 1) }
t { Kernel.respond_to?(:puts, true) }
t { Object.method_defined?(:to_s) }
t { String.instance_methods(false).include?(:upcase) }
t { String.instance_method(:upcase).class }
t { 5.instance_of?(Integer) }
t { 5.kind_of?(Numeric) }
t { Integer.ancestors.include?(Comparable) }
t { Integer.superclass }
t { Class.superclass }
t { Module.superclass }
t { BasicObject.superclass }
t { Integer.name }
t { Class.new.name }
t { Module.new.to_s.class }
t { Comparable.class }
t { Struct.new(:a).superclass }
t { StandardError.superclass }
t { NoMethodError.superclass }
t { KeyError.superclass }
t { FrozenError.superclass }
t { StopIteration.superclass }
t { FloatDomainError.superclass }
t { Errno::ENOENT.superclass }
t { Errno::ENOENT.new.errno }
t { SystemExit.superclass }
t { Interrupt.superclass }
t { LoadError.superclass }
t { NotImplementedError.superclass }
t { RangeError.superclass }
t { EncodingError.superclass }
t { FiberError.superclass }
t { ThreadError.superclass }
t { UncaughtThrowError.superclass }
t { ZeroDivisionError.superclass }
t { EOFError.superclass }
t { IOError.superclass }
t { RegexpError.superclass }
t { SecurityError.superclass }
t { SystemStackError.superclass }
t { NoMemoryError.superclass }
t { ScriptError.superclass }
t { SyntaxError.superclass }
t { SignalException.superclass }
t { LocalJumpError.superclass }
t { Encoding::UndefinedConversionError.superclass }
t { Encoding::CompatibilityError.superclass }
t { JSON rescue "nojson" }
