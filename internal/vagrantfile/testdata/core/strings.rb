s = "Hello, World"
t { s.upcase }
t { s.downcase }
t { s.swapcase }
t { s.capitalize }
t { "hello world".split.map(&:capitalize).join(" ") }
t { s.center(20, "*") }
t { s.ljust(15, ".") + "|" }
t { s.rjust(15) + "|" }
t { s[0] }
t { s[-1] }
t { s[0, 5] }
t { s[0..4] }
t { s[7..] }
t { s[/W\w+/] }
t { s[/(H)(e)/, 2] }
t { s["World"] }
t { s["zzz"] }
t { s.index("o") }
t { s.rindex("o") }
t { s.index("o", 5) }
t { s.sub("o", "0") }
t { s.gsub("o", "0") }
t { s.gsub(/o/) { |m| m.upcase } }
t { s.gsub(/(l+)/) { "<#{$1}>" } }
t { s.gsub(/(?<first>l+)/, '[\k<first>]') }
t { s.gsub(/(l)(o)/, '\2\1') }
t { s.gsub(/[eo]/, "e" => "3", "o" => "0") }
t { s.tr("lo", "01") }
t { s.tr("a-y", "b-z") }
t { s.delete("l") }
t { s.squeeze("l") }
t { s.count("lo") }
t { s.start_with?("Hell") }
t { s.end_with?("ld", "xx") }
t { s.include?("lo, W") }
t { s * 2 }
t { s + "!" }
t { s % [] rescue "x" }
t { "%s and %s" % %w[a b] }
t { "%05d|%-5d|%+d|% d" % [42, 42, 42, 42] }
t { "%x %X %o %b %e" % [255, 255, 8, 5, 12345.678] }
t { "%.2f %10.3f %-10.1f|" % [3.14159, 2.71828, 1.5] }
t { "%s" % nil }
t { "%p %p" % ["a", :b] }
t { "%c%c" % [65, "B"] }
t { "%%|%5s|%-5s|" % ["ab", "cd"] }
t { "%08.3f" % 3.14159 }
t { "%3d%%" % 50 }
t { "%<a>d-%<b>s" % { a: 1, b: "x" } }
t { "%{a}-%{b}" % { a: 1, b: "x" } }
t { format("%-8s%s", "ab", "cd") }
t { format("%d", 3.99) }
t { format("%d", "42") }
t { format("%s", [1, 2]) }
t { format("%5.1f%%", 12.345) }
t { format("%,d", 1) }
t { "abc".succ }
t { "az".succ }
t { "zz".succ }
t { "a9".succ }
t { "Zz".succ }
t { "1.9".succ }
t { "abc".ord }
t { 97.chr }
t { "abc".bytes }
t { "abc".chars }
t { "a\nb\nc".lines }
t { "a\nb\nc\n".lines(chomp: true) }
t { "a\nb\nc".each_line.to_a }
t { "a,b,,c,,".split(",") }
t { "a,b,,c,,".split(",", -1) }
t { "a,b,c".split(",", 2) }
t { "a b  c".split(" ") }
t { "a b  c".split(/ /) }
t { "abc".split("") }
t { "a1b2c3".split(/\d/) }
t { "a1b2c3".split(/(\d)/) }
t { "  abc  ".strip }
t { "  abc  ".lstrip }
t { "  abc  ".rstrip }
t { "xxabcxx".delete_prefix("xx").delete_suffix("xx") }
t { "abc\n".chomp }
t { "abc".chomp("c") }
t { "abc".chop }
t { "abc".reverse }
t { "abc".hash == "abc".hash }
t { "abc" <=> "abd" }
t { "abc" == "abc" }
t { "abc".eql?("abc") }
t { "abc".equal?("abc") }
t { "abc".freeze.frozen? }
t { "abc".frozen? }
t { :abc.to_proc.call("x") rescue "e" }
t { "abc".to_sym }
t { "hello world".to_sym.inspect }
t { "a-b".to_sym }
t { "12".to_i }
t { "12abc".to_i }
t { "abc".to_i }
t { "0x1f".hex }
t { "0b11".to_i(2) }
t { "z".to_i(36) }
t { "  42  ".to_i }
t { "1_000".to_i }
t { "3.7xyz".to_f }
t { "1e3".to_f }
t { ".5".to_f }
t { "abc".to_f }
t { Integer("42") }
t { Integer("0x1f", 16) }
t { Integer("  42  ") }
t { Integer("4 2") }
t { Integer(nil) }
t { Integer("abc", exception: false) }
t { Float("1.5") }
t { Float("abc") }
t { Float("1e3") }
t { String(12) }
t { Array(nil) }
t { Array([1]) }
t { Array(1..3) }
t { Array("a") }
t { Array({ a: 1 }) }
t { "abc".each_char.to_a }
t { "abc".each_char.with_index.map { |c, i| "#{i}#{c}" } }
t { "ab".unpack("C*") }
t { [97, 98].pack("C*") }
t { [1, 2].pack("s*").bytesize }
t { ["abc"].pack("m") }
t { "YWJj\n".unpack1("m") }
t { ["616263"].pack("H*") }
t { "abc".unpack1("H*") }
t { "abc".sum }
t { "snake_case_word".split("_").map.with_index { |w, i| i.zero? ? w : w.capitalize }.join }
t { "CamelCaseWord".gsub(/([A-Z])/) { "_" + $1.downcase }.sub(/\A_/, "") }
t { "a%b" % [] rescue "e" }
t { "tEsT".casecmp("TEST") }
t { "tEsT".casecmp?("test") }
t { "abc".between?("abb", "abd") }
t { "title".center(11).length }
t { "abc".insert(1, "X") }
t { "abc".prepend(">") }
t { "abc".replace("x") }
t { "abc".slice(1..) }
t { s = +"abcdef"; s.slice!(1, 2); s }
t { s = +"abc"; s[1] = "XYZ"; s }
t { s = +"abc"; s[/b/] = "B"; s }
t { s = +"abc"; s << "d" << 101; s }
t { s = +"abc"; s.concat("d", "e"); s }
t { "ab".ljust(1) }
t { "abc".partition("b") }
t { "abcbd".rpartition("b") }
t { "abc".partition("x") }
t { "a.b.c".partition(".") }
t { "line1\nline2".each_line.map(&:chomp) }
t { "abc".match?(/b/) }
t { "abc".match(/(?<x>b)/)[:x] }
t { "abc".match(/(?<x>b)/).pre_match }
t { "abc".match(/z/) }
t { "foo bar".scan(/\w+/) }
t { "foo bar".scan(/(\w)(\w)/) }
t { "a1b22".scan(/[a-z]\d+/) }
t { "test".then { |x| x + "!" } }
t { "%s" % "é" }
t { "abc".encoding.to_s }
t { "abc".force_encoding("ASCII-8BIT").encoding.to_s }
t { "abc".b.encoding.to_s }
t { "abc".valid_encoding? }
t { "abc".unicode_normalize rescue "x" }
t { "ß".upcase }
t { "ǅ".downcase }
t { "İ".downcase.length }
t { "abc".dump }
t { "a\tb\u0001\eé".dump }
t { "a\tb\u0001\eé".inspect }
t { "éあ".inspect }
t { "\xff".inspect }
t { "\xff".valid_encoding? }
t { "a\\b".inspect }
t { 'a"b'.inspect }
t { "\#{x}".inspect }
t { "#x #$ #@".inspect }
t { :"a b".inspect }
t { :"a=".inspect }
t { :"a?".inspect }
t { :"9a".inspect }
t { :+.inspect }
t { :[]=.inspect }
t { :"foo=bar".inspect }
t { %s(sym).inspect }
t { "abc".to_s.equal?("abc") }
t { "ab" "cd" }
t { ?a }
t { ?a + ?b }
t { "abc".object_id == "abc".object_id }
t { :a.object_id == :a.object_id }
t { "abc".itself }
t { "hello"*0 }
t { "a".."e" }
t { ("a".."e").to_a }
t { ("a".."e").step(2).to_a }
t { ("az".."bc").to_a }
t { "abc".each_grapheme_cluster.to_a rescue "x" }
