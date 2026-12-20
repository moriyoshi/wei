# ruby>=3.4
# ruby<4.0
# The messages of the errors, as Ruby 3.4 words them (other versions put the address or the length into them).
require "ipaddr"
def ip(*a); IPAddr.new(*a); end
["", "1.2.3", "1.2.3.4.5", "256.1.1.1", "1.2.3.-4", "01.2.3.4", "a.b.c.d", "1.2.3.4/33", "1.2.3.4/-1", "1.2.3.4/x", "::1/129", ":::", "1::2::3",
 "12345::", "1:2:3:4:5:6:7", "1:2:3:4:5:6:7:8:9", "::g", "1.2.3.4/255.0.255.0", "::1.2.3", "1.2.3.4 ", " 1.2.3.4", "1.2.3.4/", "nope", "::ffff:1.2.3.256"].each do |a|
  tm("bad #{a.inspect}") { ip(a).to_s }
end

tm("int toobig") { ip(2**32, Socket::AF_INET) }
tm("int neg") { ip(-1, Socket::AF_INET) }
tm("int nofamily") { ip(1) }
tm("family bad") { ip("1.2.3.4", 99) }
tm("family mismatch") { ip("1.2.3.4", Socket::AF_INET6) }
tm("family mismatch2") { ip("::1", Socket::AF_INET) }
tm("nil") { ip(nil) }
tm("include bad") { n.include?("zz") }
tm("mask bad") { ip("1.2.3.4").mask(33) }
tm("mask bad2") { ip("1.2.3.4").mask("zzz") }
tm("mask bad3") { ip("1.2.3.4").mask(-1) }
tm("mask bad4") { ip("1.2.3.4").mask("::1") }
tm("mapped bad") { ip("::1").ipv4_mapped }
tm("compat bad") { ip("::1").ipv4_compat }
tm("ntop bad") { IPAddr.ntop("abc".b) }
tm("ip6_arpa bad") { ip("1.2.3.4").ip6_arpa }
tm("succ edge") { ip("255.255.255.255").succ }
tm("succ edge6") { ip("ffff:ffff:ffff:ffff:ffff:ffff:ffff:ffff").succ }
tm("zone set bad") { x = ip("fe80::1"); x.zone_id = "wlan0" }
tm("zone set4") { x = ip("1.2.3.4"); x.zone_id = "%wlan0" }
tm("prefix= bad") { x = ip("10.1.2.3"); x.prefix = "16" }
tm("cmp bad") { ip("1.2.3.4") < ip("::1") }
