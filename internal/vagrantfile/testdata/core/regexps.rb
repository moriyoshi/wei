t { "hello world" =~ /o w/ }
t { $~[0] }
t { "hello world" =~ /(?<first>\w+) (?<second>\w+)/ ; [$~[:first], $2, $1, $`, $'] }
t { "abc" =~ /z/ ; $~ }
t { m = /(\d+)-(\d+)/.match("tel 03-1234 x"); [m[0], m[1], m[2], m.pre_match, m.post_match, m.begin(0), m.end(1), m.captures, m.names] }
t { m = /(?<y>\d+)-(?<m>\d+)/.match("2020-05"); [m[:y], m["m"], m.names, m.named_captures, m.to_a] }
t { /(?<y>\d+)-(?<m>\d+)/ =~ "2020-05"; nil }
t { "a1b2".gsub(/\d/) { |d| (d.to_i * 2).to_s } }
t { "a1b2".gsub(/(?<d>\d)/, '<\k<d>>') }
t { "a1b2".gsub(/\d/, "0" => "zero", "1" => "one") }
t { "a1b2".gsub(/(\w)(\d)/, '\2\1') }
t { "a1b2".gsub(/(\w)(\d)/, "\\2\\1") }
t { "a.b".gsub(".", "-") }
t { "a.b".gsub(/\./, "-") }
t { "path/to/file".gsub("/", "\\") }
t { "a\\b".gsub("\\", "/") }
t { "abc".gsub(/b/, '[\0]') }
t { "abc".gsub(/b/, "[\\&]") }
t { "abc".sub(/(?<x>b)/) { $~[:x].upcase } }
t { "abc".gsub(/(b)/) { $1 + $1 } }
t { "hello".gsub(/l/).with_index.map { |m, i| "#{m}#{i}" } rescue "x" }
t { "aaa".sub(/a/, "b") }
t { "aaa".gsub(/a*/, "-") }
t { "abc".gsub(//, "-") }
t { "hello world".scan(/o/) }
t { "hello world".scan(/(o)(.)/) }
t { "a1b22".scan(/\d+/) { |m| print m }; nil }
t { "foo.bar".split(".") }
t { "foo.bar".split(/\./) }
t { "a, b;c".split(/[,;]\s*/) }
t { "2020-01-02".split("-").map(&:to_i) }
t { "abc".match?(/B/i) }
t { "abc" !~ /z/ }
t { "AbC".swapcase =~ /aBc/ }
t { "line1\nline2" =~ /^line2$/ }
t { "line1\nline2" =~ /\Aline2/ }
t { "line1\nline2" =~ /line1.line2/m }
t { "line1\nline2" =~ /line1.line2/ }
t { "a b" =~ /a\sb/ }
t { "a_b" =~ /\Aa\wb\z/ }
t { "ab12" =~ /\A[[:alpha:]]+[[:digit:]]+\z/ }
t { "ab12" =~ /\A\h+\z/ }
t { "ab12cd" =~ /\d+/ }
t { "日本語" =~ /\A[[:alpha:]]+\z/ }
t { "日本語abc" =~ /\A\w+\z/ }
t { "日本語" =~ /語/ }
t { "日本語".index(/語/) }
t { "日本語"[/本./] }
t { "éa" =~ /\A\w\w\z/ }
t { "Éa".match?(/\Aéa\z/i) }
t { "x" =~ /(?=x)/ }
t { "foobar" =~ /foo(?=bar)/ }
t { "foobaz"[/foo(?!bar)/] }
t { "price: $5"[/(?<=\$)\d+/] }
t { "a,b" =~ /(?<!x),/ }
t { "aaa"[/a{2}/] }
t { "aaa"[/a{2,}?/] }
t { "abcabc"[/(abc)\1/] }
t { "abab"[/(?<p>ab)\k<p>/] }
t { "ab" =~ /a(?:b)/ ; $1 }
t { "ab"[/(a)|(b)/, 2] }
t { /a/.source }
t { /a/i.options }
t { /a/mix.inspect }
t { /a\/b/.source }
t { Regexp.new("a.c").match?("abc") }
t { Regexp.new("a.c", Regexp::IGNORECASE).match?("ABC") }
t { Regexp.escape("a.b*c") }
t { Regexp.union("a", "b.c") }
t { Regexp.union(/a/, /b/i) }
t { Regexp.union(%w[x y]).source }
t { /#{Regexp.escape("a+b")}/.match?("a+b") }
t { /a/ == /a/ }
t { /a/.to_s }
t { /(a)(b)?/.match("a").to_a }
t { /(a)(b)?/.match("a").captures }
t { /x/.match("a") }
t { /(?<n>a)/.names }
t { "abc".match(/b/) { |m| m[0] * 2 } }
t { /b/.match("abc", 2) }
t { "foo bar baz".match(/(?<a>\w+) (?<b>\w+)/).values_at(:a, :b) rescue "x" }
t { $~ = nil; $1 }
t { "ab" =~ /(a)(b)/; [$1, $2, $3, $+] }
t { "ab" =~ /(a)(b)/; $~.pre_match + $~.post_match }
t { "aXb".tr("X", "-") }
t { "hello"[1..-2] }
t { "hello" =~ /l+/; $~.offset(0) }
t { "x=1;y=2".scan(/(\w)=(\d)/).to_h }
t { "x=1;y=2".split(";").map { |kv| kv.split("=") }.to_h }
t { "CamelCaseString".scan(/[A-Z][a-z]+/) }
t { "a-b_c d".split(/[-_ ]/) }
t { "  lead".sub(/\A\s+/, "") }
t { "trail  ".sub(/\s+\z/, "") }
t { "192.168.1.10" =~ /\A(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})\z/ ? [$1, $4] : nil }
t { "a\tb".gsub(/\t/, "  ") }
t { "a\nb".gsub(/\n/, "\\n") }
t { "tab\there".inspect }
t { "x".match?(/\A\z/) }
t { "".match?(/\A\z/) }
t { "abc".each_char.select { |c| c =~ /[ac]/ } }
t { "abc".grep(/b/) rescue "x" }
t { %w[abc bcd cde].grep(/b/) }
t { %w[abc bcd cde].grep_v(/b/) }
t { [1, "a", :b, 2.0].grep(Numeric) }
t { %w[a b].map { |x| x =~ /a/ ? 1 : 0 } }
t { case "x" when /y/ then 1 when /x/ then 2 end }
t { "ab12".slice(/\d+/) }
t { s = +"ab12"; s.slice!(/\d+/); s }
t { "2020-05-06".match(/(\d+)-(\d+)-(\d+)/).captures.map(&:to_i) }
t { "ab".start_with?(/a/) }
t { "x1y2".tr("0-9", "") }
t { "x1y2".delete("0-9") }
t { "hello world".each_char.chunk_while { |a, b| a != " " && b != " " }.map(&:join) }
t { "1,234".delete(",").to_i }
t { "foo_bar".split("_").map(&:capitalize).join }
t { "key: value # comment".sub(/\s*#.*/, "") }
t { "abc".unpack("a1 a1 a1") }
t { "a%20b".gsub(/%(\h\h)/) { $1.hex.chr } }
t { "https://example.com:8080/x"[%r{\Ahttps?://([^/:]+)(?::(\d+))?}, 2] }
t { "dev".match(/\A(?:dev|prod)\z/) ? 1 : 0 }
t { "/etc/hosts".match(%r{/(\w+)$})[1] }
t { "ab"=~/(?i)AB/ }
t { "ab" =~ /a b/x }
t { "foo\\bar" =~ /\\/ }
t { "é" =~ /é/ }
t { "é" =~ /́/ }
t { "😀" =~ /\u{1F600}/ }
t { "aé😀".scan(/./) }
t { "a　b".split(/\s/) }
t { "a b" =~ /\s/ }
t { "٣" =~ /\d/ }
t { "٣" =~ /[[:digit:]]/ }
t { "Ａ" =~ /\w/ }
