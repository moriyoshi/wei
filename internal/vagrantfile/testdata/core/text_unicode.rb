# ruby>=3.0
j = "日本語のテキスト"
t { j.length }
t { j.bytesize }
t { j.reverse }
t { j.chars }
t { j[0, 3] }
t { j[-3..] }
t { j.index("の") }
t { j.byteindex("の") rescue "x" }
t { j.byteslice(0, 3) }
t { j.byteslice(0, 4) }
t { j.byteslice(0, 4).valid_encoding? }
t { j.center(20, "*") }
t { j.ljust(10, "。") }
t { j + "です" }
t { j * 2 }
t { j.include?("テキ") }
t { j.sub("本", "ホン") }
t { j.tr("日本", "ab") }
t { j.split("の") }
t { j =~ /語/ }
t { j.scan(/[ぁ-ん]+/) }
t { j.unpack("U*").first(3) }
t { [26085, 26412].pack("U*") }
t { j.ord }
t { 26085.chr(Encoding::UTF_8) }
t { 0x65e5.chr("UTF-8") }
t { "é".bytes }
t { "é".unpack("U*") }
t { "é".encoding.to_s }
t { "é".upcase }
t { "É".downcase }
t { "ÀÉÎ".swapcase }
t { "éa".capitalize }
t { "ａｂｃ".upcase }
t { "ｱｲｳ".length }
t { "😀".length }
t { "😀".bytesize }
t { "😀".inspect }
t { "😀".ord }
t { "😀a".reverse }
t { "a😀b".chars }
t { "a😀b"[1] }
t { "a😀b".slice(1, 2) }
t { "👨‍👩‍👧".length }
t { "é".length }
t { "日本".encode("UTF-8").encoding.to_s }
t { "日本".force_encoding("ASCII-8BIT").length }
t { "日本".b.inspect }
t { "日本".dup.force_encoding("BINARY").force_encoding("UTF-8") == "日本" }
t { "日本".encode("UTF-16LE").bytesize }
t { "abc".encode("UTF-16BE").bytes }
t { "café".encode("ISO-8859-1").bytes }
t { "日本".encode("ASCII") }
t { "日本".encode("ASCII", undef: :replace) }
t { "日本".encode("ASCII", undef: :replace, replace: "?") }
t { "日本".encode("ASCII", fallback: { "日" => "ni", "本" => "hon" }) }
t { "a\xffb".scrub }
t { "a\xffb".scrub("?") }
t { "a\xffb".scrub { |b| "<#{b.unpack1("H*")}>" } }
t { "a\xffb".encode("UTF-8", invalid: :replace) rescue "x" }
t { "abc".unpack("a2") }
t { "日本語".each_char.map(&:ord) }
t { "日本語".each_byte.first(3) }
t { "日本語".sum }
t { "日本語".hash == "日本語".dup.hash }
t { "日本語" <=> "日本" }
t { "日本語" == "日本語" }
t { "あ" < "い" }
t { %w[b あ a ア].sort }
t { %w[é e f].sort }
t { "日本語".ljust(2) }
t { "%-6s|" % "日本" }
t { "%6s|" % "日本" }
t { "%.1s" % "日本" }
t { "%c" % 26085 }
t { "%5s" % "é" }
t { "日本語".succ }
t { "あ".succ }
t { "日本語".start_with?("日") }
t { "日本語".delete("本") }
t { "日本語".count("日本") }
t { "日本語".squeeze }
t { "日日本".squeeze }
t { "ああ".squeeze }
t { "日本語".insert(1, "-") }
t { "日本語".slice(1..) }
t { "日本語".each_line.to_a }
t { "日本\n語\n".lines }
t { "日本語".to_sym }
t { "日本語".to_sym.inspect }
t { :"日本語".to_proc.call("x") rescue "e" }
t { { "日本" => 1 } }
t { { "日本": 1 } }
t { { "日本" => 1 }.to_a }
t { "日本語".downcase }
t { "日本語".freeze.frozen? }
t { "日本語".to_s.encoding.to_s }
t { __ENCODING__.to_s }
t { Encoding.default_external.to_s }
t { Encoding.default_internal.inspect }
t { "x".encoding == Encoding::UTF_8 }
t { Encoding::UTF_8.name }
t { Encoding::BINARY.to_s }
t { Encoding::ASCII_8BIT.name }
t { Encoding::US_ASCII.to_s }
t { "é".b.length }
t { "é".b.force_encoding("UTF-8") == "é" }
t { ("é".b + "a").encoding.to_s }
t { ("a".b + "é").encoding.to_s }
t { "é".ascii_only? }
t { "a".ascii_only? }
t { "é" == "\xC3\xA9" }
t { "あ".bytes }
t { "\xE3\x81\x82" == "あ" }
t { "\u{1F600}".bytes }
t { "\u{61 62 63}" }
t { "あいう".tr("あ-う", "ア-ウ") }
t { "Ａ".ord }
t { "日本語".center(9, "あ") }
t { "日本語".unpack("U2") }
