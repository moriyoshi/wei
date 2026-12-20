# ruby>=3.4
# ruby<4.0
require "json"
t("g1") { JSON.generate("a b c") }
t("g2") { JSON.generate("a\xffb") }
t("g5") { JSON.generate("日本", ascii_only: true) }
t("g6") { JSON.generate("a/b</script>", script_safe: true) }
t("g7") { JSON.generate("\u007f\u0000\e") }
t("g8") { JSON.parse('"a\xffb"') }
t("g9") { JSON.parse(%q("é😀\ud83d")) }
t("g10") { JSON.parse('"a\qb"') }
t("g11") { JSON.parse("[1, /* c */ 2] // x") }
t("g12") { JSON.parse("[1, /* c 2]") }
t("g13") { JSON.parse("\"a\nb\"") }
t("g14") { JSON.parse("-Infinity") }
t("g15") { JSON.parse("-") }
t("g16") { JSON.parse("[1e5, 1E-2, -0, 0.0, 12345678901234567890]") }
t("g17") { JSON.parse('{"a":1,"b":2,"a":3}') }
t("g18") { JSON.parse('{"a":1}', symbolize_names: true) }
t("g19") { JSON.parse("[1]\n\n") }
t("g20") { JSON.parse(" ") }
t("g21") { JSON.parse("nul") }
t("g22") { JSON.parse('{"a":}') }
t("g23") { JSON.parse('[1,]') }
t("g24") { JSON.generate(1.0/3) }
t("g25") { JSON.generate(10**20) }
t("g26") { JSON.generate(1e20) }
t("g27") { JSON.generate(1e-5) }
t("g28") { JSON.generate([1.0, 2.5e-10, 1e100]) }
t("g29") { {1 => 2, nil => 3, :a => 4}.to_json }
t("g30") { JSON.generate("a" => Time.at(0).utc) }
t("g31") { JSON.pretty_generate("a" => [], "b" => {}, "c" => [1, [2]]) }
t("c1") { JSON.parse("[1, /* c */ 2]") }
t("c2") { JSON.parse("[1, /* c */ 2]\n// x\n") }
t("c3") { JSON.parse("[1, // x\n 2]") }
t("c4") { JSON.parse("// x") }
t("c5") { JSON.parse("[1] // x") }
t("c6") { JSON.parse("/* a */ [1] /* b */") }
t("c7") { JSON.parse('{"a" /* c */ : /* d */ 1 /* e */ , "b":2}') }
t("c8") { JSON.parse('"\ud83d"') }
t("c9") { JSON.parse('"\ude00"') }
t("c10") { JSON.parse('"\ud83dx"') }
t("c11") { JSON.parse('"\u00"') }
t("c12") { JSON.parse('/ [1]') }
t("c13") { JSON.parse("[1]/") }
