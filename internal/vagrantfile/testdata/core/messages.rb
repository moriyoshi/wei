# ruby>=3.4
tm { foo }
tm { self.foo }
tm { foo() }
tm { foo(1) }
tm { nil.foo }
tm { 1.foo }
tm { Object.new.foo.bar }
tm { Class.foo }
tm { Kernel.foo }
tm { "a".foo }
tm { [].foo }
tm { :s.foo }
tm { Foo }
tm { Math::Foo }
tm { x = Object.new; x.instance_eval { foo } }
tm { @a.foo }
tm { 3.upto }
tm { [1].first(1, 2) }
tm { Integer("a") }
tm { "a".to_sym.unknown }
tm { Hash.new.fetch(:a) }
tm { [].fetch(3) }
tm { { a: 1 }.fetch("a") }
tm { "x".frozen_foo }
tm { true.foo }
tm { 1.5.foo }
tm { (1..2).foo }
tm { raise "plain" }
tm { Comparable.foo }
tm { def m(a); end; m }
tm { def m2(a, b = 1); end; m2 }
tm { def m3(a:); end; m3 }
tm { def m4(a:); end; m4(a: 1, b: 2) }
tm { def m5; end; m5(1) }
tm { [1, 2].first("x") }
tm { Integer(nil) }
tm { "a" + nil }
tm { "a" + 1 }
tm { 1 + "a" }
tm { 1 + nil }
tm { [1] + 1 }
tm { [3, "a"].sort }
tm { 1 / 0 }
tm { 1 % 0 }
tm { Float("a") }
tm { nil + 1 }
tm { Object.new <=> 1; Object.new < 1 }
tm { :a <=> 1; :a + 1 }
tm { "abc".freeze << "d" }
tm { [1].freeze << 2 }
tm { { a: 1 }.freeze[:b] = 1 }
tm { A_CONSTANT_X }
tm { obj = Object.new; obj.instance_variable_get("bad") }
tm { Hash.new.fetch("k") }
tm { ENV.fetch("NOPE_X") }
tm { File.read("/nonexistent") }
tm { raise ArgumentError }
tm { "abc".center }
tm { "abc".center(1, "") }
tm { "a" * -1 }
tm { loop { raise StopIteration }; raise "after" }
tm { catch(:a) { throw :b } }
tm { :sym.unknown_thing(1) }
