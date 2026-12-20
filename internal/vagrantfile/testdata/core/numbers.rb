t { 7 / 2 }
t { -7 / 2 }
t { 7 % 3 }
t { -7 % 3 }
t { 7.divmod(-2) }
t { -7.divmod(2) }
t { 7.remainder(-3) }
t { 7.fdiv(2) }
t { 2**10 }
t { 2**-1 }
t { 2**0.5 }
t { 2**100 }
t { (2**100).class }
t { 10**20 }
t { 10**20 / 3 }
t { -(2**70) }
t { (2**64).to_s(16) }
t { 123456789 * 987654321 }
t { 12345678901234567890 * 98765432109876543210 }
t { (10**30).digits.size }
t { 255.to_s(2) }
t { 255.to_s(16) }
t { "ff".to_i(16) }
t { 255.digits }
t { 10.gcd(4) }
t { 10.lcm(4) }
t { 10.pow(3, 7) }
t { Integer.sqrt(50) }
t { Math.sqrt(16) }
t { Math.sqrt(2) }
t { Math.cbrt(27) }
t { Math.log(Math::E) }
t { Math.log2(8) }
t { Math.log10(1000) }
t { Math.hypot(3, 4) }
t { Math::PI }
t { Math.sin(0) }
t { Math.sqrt(-1) }
t { 1.0 / 3 }
t { 2.0 / 3 }
t { 10.0 / 3 }
t { 1.1 + 2.2 }
t { 0.1 + 0.2 }
t { 100.0 }
t { 1e2 }
t { 1.5e-7 }
t { 1e15 }
t { 1e16 }
t { 123456789012345.0 }
t { 1234567890123456.0 }
t { 12345678901234567.0 }
t { 0.0001 }
t { 0.00001 }
t { 1.0e-10 }
t { -0.0 }
t { 3.0e100 }
t { 1.7976931348623157e308 }
t { Float::MAX }
t { Float::MIN }
t { Float::EPSILON }
t { Float::INFINITY }
t { -Float::INFINITY }
t { Float::NAN.nan? }
t { 0.0 / 0.0 }
t { 1 / 0.0 }
t { 3.7.floor }
t { 3.2.ceil }
t { -3.7.floor }
t { -3.2.ceil }
t { 3.5.round }
t { 4.5.round }
t { -3.5.round }
t { 2.5.round(half: :even) }
t { 2.5.round(half: :up) }
t { 2.5.round(half: :down) }
t { 3.14159.round(2) }
t { 3.15.round(1) }
t { 2.675.round(2) }
t { 1234.5678.round(-2) }
t { 1234.round(-2) }
t { 1250.round(-2) }
t { 1234.5678.floor(2) }
t { 1234.5678.ceil(2) }
t { 1234.5678.truncate(1) }
t { 1234.floor(-2) }
t { 1234.ceil(-2) }
t { 3.7.to_i }
t { -3.7.to_i }
t { 3.7.truncate }
t { 3.to_f }
t { 3.0.to_i.class }
t { 3.0 == 3 }
t { 3.eql?(3.0) }
t { 3.equal?(3) }
t { 3 <=> 4 }
t { 3 <=> "a" }
t { 3.zero? }
t { 0.zero? }
t { 3.positive? }
t { -3.negative? }
t { 3.even? }
t { 3.odd? }
t { 3.succ }
t { 3.pred }
t { -3.abs }
t { 3.14.abs }
t { 5.clamp(1, 3) }
t { 5.clamp(..3) }
t { 5.between?(1, 10) }
t { 10.0.to_s }
t { 10.5.to_s }
t { 1e20.to_s }
t { 1e20.to_i }
t { 12.34.to_s }
t { 100.to_s.rjust(5, "0") }
t { 1234567.to_s.reverse.scan(/\d{1,3}/).join(",").reverse }
t { 1234567.89.to_s }
t { 3.times.to_a }
t { 1.upto(4).to_a }
t { 4.downto(1).to_a }
t { 1.step(10, 3).to_a }
t { 10.step(1, -4).to_a }
t { 1.0.step(2.0, 0.5).to_a }
t { (1..10).step(2).to_a }
t { (1.0..2.0).step(0.5).to_a }
t { 0.step(1, 0.25).to_a }
t { ((1..10) % 3).to_a }
t { (1..10).sum }
t { (1...10).size }
t { (1..10).include?(5) }
t { (1..10) === 5 }
t { (1..).first(3) }
t { (..5).include?(3) }
t { (1..10).min }
t { (1..10).max }
t { (1...10).max }
t { (1.0..2.0).include?(1.5) }
t { ("a".."e").include?("c") }
t { (1..3).to_a.reverse }
t { (1..3).reverse_each.to_a }
t { (3..1).to_a }
t { (1..3).minmax }
t { (1..0).sum }
t { (1..3).inject(:*) }
t { (1..3).each_with_index.to_a }
t { (1..3).cover?(2..3) }
t { Rational(1, 3) }
t { Rational(1, 3) + Rational(1, 6) }
t { 1r / 3 }
t { 0.5.to_r }
t { 3.to_r }
t { Rational(6, 4) }
t { Complex(1, 2) * Complex(0, 1) rescue "x" }
t { 10.divmod(3) }
t { 10.0.divmod(3) }
t { 10 % 3.0 }
t { -1 % 3.5 }
t { 1_000_000 }
t { 0x1f }
t { 0b101 }
t { 0o17 }
t { 017 }
t { 1e3.to_i }
t { 12.3e1 }
t { 5.bit_length }
t { 5 & 3 }
t { 5 | 3 }
t { 5 ^ 3 }
t { ~5 }
t { 1 << 10 }
t { 1 << 70 }
t { -8 >> 1 }
t { 5[0] }
t { 5.0.floor.class }
t { 5.5.divmod(2) }
t { rand.class }
t { rand(10).class }
t { rand(1..6).between?(1, 6) }
t { Random.rand(3).class }
t { Integer === 3 }
t { Numeric === 3.0 }
t { 3.is_a?(Comparable) }
t { 3.integer? }
t { 3.0.integer? }
t { 3.finite? }
t { 3.0.infinite? }
t { (1.0 / 0).infinite? }
t { 1234.5678.to_s }
t { 100.0.to_s }
t { 1e100.to_s }
t { 1.23456789012345678.to_s }
t { 0.1 * 3 }
t { 1.0 - 0.9 }
t { 4.35 * 100 }
t { 33.33.to_s }
t { 5.0e-324 }
t { 123e18 }
t { 9007199254740993 }
t { 9007199254740993.0 }
t { 10.0.floor }
t { 10.9.to_i }
t { 1.23456e-5.round(7) }
t { 1e-7.round(3) }
t { 12345.6789.round(2).to_s }
t { 5.fdiv(3).round(3) }
t { (0.1 + 0.2).round(2) }
t { 100.0.round(2) }
t { 100.round(2) }
t { 100.to_f.round }
t { 1.5.floor.to_s + "%" }
t { "%.1f" % 0.05 }
t { "%.1f" % 0.15 }
t { "%.1f" % 0.25 }
t { "%.0f" % 0.5 }
t { "%.0f" % 1.5 }
t { "%.2f" % 1.005 }
t { "%5.1f|%-8.3e|%G" % [3.14159, 31415.9, 0.00001234] }
t { "%g" % 1234567.0 }
t { "%g" % 123456.0 }
t { "%g" % 0.0001 }
t { "%s" % 1.0 }
t { "%s" % 1e20 }
t { "%d" % 2**70 }
t { "%x" % -255 }
t { "%b" % 10 }
t { "%08b" % 10 }
t { "%+.2e" % 12345.678 }
t { "%e" % 0 }
t { "%10.4s|" % "abcdefgh" }
t { "%-+5d|" % 3 }
t { "% d" % -3 }
t { "%#x %#o %#b" % [255, 8, 5] }
t { "%c" % 10 }
t { "%5c|" % "x" }
t { "%.3s" % "abcdef" }
t { "%*d" % [5, 42] }
t { "%-*d|" % [5, 42] }
t { "%2$s %1$s" % ["a", "b"] }
t { "%s %s" % ["a"] }
t { "%d" % "x" }
t { "%d" % nil }
t { "%f" % "1.5" }
t { "%s" % :sym }
t { "%p" % [nil] }
t { "%-5s|%5s|" % [:ab, nil] }
t { "%05.1f" % -2.5 }
t { "%+05d" % 42 }
t { "%.10g" % 0.1 }
t { "%.17g" % 0.1 }
