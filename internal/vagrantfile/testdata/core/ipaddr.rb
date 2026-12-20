# ruby>=3.4
# IPAddr as in Ruby 3.4 and 4.0 (older ones differ in the edge cases: the zone, ::ffff:127.0.0.1, the mask of ipv4_mapped, netmask).
require "ipaddr"
def ip(*a); IPAddr.new(*a); end
%w[192.168.1.5 192.168.1.5/24 10.0.0.0/8 0.0.0.0/0 255.255.255.255 1.2.3.4/32 10.1.2.3/255.255.0.0
   ::1 :: 3ffe:505:2::1 3ffe:505:2::1/48 fe80::1 2001:db8::/32 2001:db8:0:0:1:0:0:1 2001:0db8:0000:0000:0000:0000:0000:0001
   ::ffff:1.2.3.4 ::1.2.3.4 ::a:b ::ffff:a:b 1:2:3:4:5:6:7:8 1:0:0:0:0:0:0:8 1:0:0:2:0:0:0:8 0:0:0:0:0:0:0:0 1:0:2:0:3:0:4:0
   [::1] ::1/128 ::/0 ABCD::EF fe80::1%eth0].each do |a|
  tm("new #{a}") { i = ip(a); [i.to_s, i.to_string, i.to_i, i.inspect, i.prefix, i.ipv4?, i.ipv6?, i.family] }
end
["", "1.2.3", "1.2.3.4.5", "256.1.1.1", "1.2.3.-4", "01.2.3.4", "a.b.c.d", "1.2.3.4/33", "1.2.3.4/-1", "1.2.3.4/x", "::1/129", ":::", "1::2::3",
 "12345::", "1:2:3:4:5:6:7", "1:2:3:4:5:6:7:8:9", "::g", "1.2.3.4/255.0.255.0", "::1.2.3", "1.2.3.4 ", " 1.2.3.4", "1.2.3.4/", "nope", "::ffff:1.2.3.256"].each do |a|
  t("bad #{a.inspect}") { ip(a).to_s }
end
tm("int4") { ip(3232235777, Socket::AF_INET).to_s }
tm("int6") { ip(1, Socket::AF_INET6).to_s }
t("int nofamily") { ip(1) }
t("int toobig") { ip(2**32, Socket::AF_INET) }
t("int neg") { ip(-1, Socket::AF_INET) }
t("family bad") { ip("1.2.3.4", 99) }
t("family mismatch") { ip("1.2.3.4", Socket::AF_INET6) }
t("family mismatch2") { ip("::1", Socket::AF_INET) }
tm("default") { ip.to_s }
t("nil") { ip(nil) }
tm("error classes") { [IPAddr::Error.superclass, IPAddr::InvalidAddressError.superclass, IPAddr::AddressFamilyError.superclass, IPAddr::InvalidPrefixError.superclass] }
n = ip("192.168.1.0/24")
tm("include") { ["192.168.1.7", "192.168.2.7", "192.168.1.0/25", "192.168.0.0/16", "::1"].map { |x| n.include?(x) } }
tm("include obj") { [n.include?(ip("192.168.1.9")), n === ip("192.168.1.9"), n === "192.168.1.255", n === ip("10.0.0.1")] }
tm("include int") { [n.include?(3232235777), n.include?(1)] }
t("include bad") { n.include?("zz") }
tm("include6") { ip("2001:db8::/32").include?("2001:db8:1::5") }
tm("include6b") { [ip("2001:db8::/32").include?("2001:db9::5"), ip("::1/128").include?("::1")] }
tm("range") { r = n.to_range; [r.first.to_s, r.last.to_s, r.class, r.first.class] }
tm("range6") { r = ip("2001:db8::/126").to_range; [r.first.to_s, r.last.to_s] }
tm("range host") { r = ip("1.2.3.4").to_range; [r.first.to_s, r.last.to_s] }
tm("range each") { ip("10.0.0.0/30").to_range.map(&:to_s) }
tm("range each2") { ip("10.0.0.2").to_range.to_a.size }
tm("range to_a") { (ip("10.0.0.1")..ip("10.0.0.4")).map(&:to_s) }
tm("range count") { (ip("10.0.0.0/24").to_range).count }
tm("range include") { ip("10.0.0.0/24").to_range.include?(ip("10.0.0.7")) }
tm("succ") { [ip("10.0.0.255").succ.to_s, ip("10.0.0.0/24").succ.to_s, ip("::ffff").succ.to_s] }
t("succ edge") { ip("255.255.255.255").succ }
t("succ edge6") { ip("ffff:ffff:ffff:ffff:ffff:ffff:ffff:ffff").succ }
tm("or") { [(ip("10.0.0.1") | ip("0.0.1.0")).to_s, (ip("10.0.0.1") | "0.0.0.6").to_s, (ip("10.0.0.1") | 2).to_s] }
tm("and") { [(ip("10.1.2.3") & ip("255.255.0.0")).to_s, (ip("10.1.2.3") & "255.0.0.0").to_s, (ip("10.1.2.3") & 0xff).to_s] }
tm("not") { [(~ip("10.0.0.1")).to_s, (~ip("::1")).to_s] }
tm("shift") { [(ip("0.0.0.1") << 8).to_s, (ip("1.0.0.0") >> 8).to_s, (ip("255.0.0.0") << 8).to_s] }
tm("mask") { [ip("192.168.1.77").mask(24).to_s, ip("192.168.1.77").mask("255.255.0.0").to_s, ip("192.168.1.77").mask("16").to_s, ip("192.168.1.77").mask(24).inspect] }
tm("mask6") { [ip("2001:db8:1:2::5").mask(48).to_s, ip("2001:db8:1:2::5").mask(48).inspect] }
t("mask bad") { ip("1.2.3.4").mask(33) }
t("mask bad2") { ip("1.2.3.4").mask("zzz") }
t("mask bad3") { ip("1.2.3.4").mask(-1) }
t("mask bad4") { ip("1.2.3.4").mask("::1") }
tm("mask frozen") { x = ip("1.2.3.4"); y = x.mask(8); [x.to_s, y.to_s] }
tm("prefix") { [ip("10.0.0.0/8").prefix, ip("10.0.0.0/255.255.255.0").prefix, ip("::/0").prefix, ip("2001:db8::/33").prefix, ip("1.2.3.4").prefix] }
tm("prefix=") { x = ip("10.1.2.3"); x.prefix = 16; [x.to_s, x.prefix, x.inspect] }
t("prefix= bad") { x = ip("10.1.2.3"); x.prefix = "16" }
tm("cmp") { [ip("1.2.3.4") <=> ip("1.2.3.5"), ip("1.2.3.4") <=> "1.2.3.4", ip("1.2.3.4") <=> ip("::1"), ip("1.2.3.4") <=> "zzz", ip("1.2.3.4") <=> nil, ip("1.2.3.4") <=> 3] }
tm("cmp ops") { [ip("1.2.3.4") < ip("1.2.3.5"), ip("1.2.3.4") >= "1.2.3.4", ip("1.2.3.4").between?(ip("1.0.0.0"), ip("2.0.0.0")), ip("1.2.3.4").clamp(ip("1.2.3.5"), ip("1.2.3.9")).to_s] }
t("cmp bad") { ip("1.2.3.4") < ip("::1") }
tm("sort") { %w[10.0.0.2 9.0.0.1 10.0.0.10 1.1.1.1].map { |x| ip(x) }.sort.map(&:to_s) }
tm("minmax") { a = %w[10.0.0.2 9.0.0.1 10.0.0.10].map { |x| ip(x) }; [a.min.to_s, a.max.to_s] }
tm("eq") { [ip("1.2.3.4") == ip("1.2.3.4"), ip("1.2.3.4") == "1.2.3.4", ip("1.2.3.4") == "1.2.3.5", ip("1.2.3.4") == nil, ip("1.2.3.4") == ip("1.2.3.4/32"), ip("1.2.3.4/24") == ip("1.2.3.0"), ip("1.2.3.4") == 16909060, ip("::1") == ip("0.0.0.1")] }
tm("eql hash") { [ip("1.2.3.4").eql?(ip("1.2.3.4")), ip("1.2.3.4").hash == ip("1.2.3.4").hash, { ip("1.2.3.4") => 1 }[ip("1.2.3.4")], [ip("1.2.3.4"), ip("1.2.3.4")].uniq.size] }
tm("native") { [ip("::ffff:1.2.3.4").native.to_s, ip("::ffff:1.2.3.4").ipv4_mapped?, ip("::1.2.3.4").ipv4_compat?, ip("::1").ipv4_compat?, ip("::1").native.to_s, ip("1.2.3.4").native.to_s] }
tm("mapped") { [ip("1.2.3.4").ipv4_mapped.to_s, ip("1.2.3.4").ipv4_compat.to_s, ip("1.2.3.4").ipv4_mapped.ipv6?, ip("1.2.3.4").ipv4_mapped.inspect] }
t("mapped bad") { ip("::1").ipv4_mapped }
t("compat bad") { ip("::1").ipv4_compat }
tm("hton") { [ip("1.2.3.4").hton, ip("::1").hton, ip("1.2.3.4").hton.encoding.to_s] }
tm("ntop") { [IPAddr.ntop("\x01\x02\x03\x04".b), IPAddr.ntop(ip("2001:db8::1").hton), IPAddr.new_ntoh("\x7f\x00\x00\x01".b).to_s] }
t("ntop bad") { IPAddr.ntop("abc".b) }
tm("loopback") { %w[127.0.0.1 127.255.0.3 128.0.0.1 ::1 ::2 ::ffff:127.0.0.1].map { |x| ip(x).loopback? } }
tm("private") { %w[10.1.1.1 172.16.0.1 172.31.255.255 172.32.0.1 192.168.0.1 192.169.0.1 8.8.8.8 fc00::1 fd12::1 fe80::1 ::ffff:10.0.0.1].map { |x| ip(x).private? } }
tm("link_local") { %w[169.254.1.1 169.253.1.1 fe80::1 fe81::1 febf::1 fec0::1].map { |x| ip(x).link_local? } }
tm("reverse") { [ip("1.2.3.4").reverse, ip("2001:db8::1").reverse, ip("2001:db8::1").ip6_arpa, ip("2001:db8::1").ip6_int] }
t("ip6_arpa bad") { ip("1.2.3.4").ip6_arpa }
tm("netmask") { [ip("1.2.3.4/20").netmask, ip("::/60").netmask] }
tm("dup") { x = ip("1.2.3.4"); y = x.dup; y = y | 1; [x.to_s, y.to_s] }
tm("string fmt") { "#{ip("10.0.0.1/8")} #{ip("::1")}" }
tm("format") { format("%s|%p", ip("10.0.0.1"), ip("10.0.0.1")) }
tm("zone") { [ip("fe80::1%eth0").zone_id, ip("fe80::1").zone_id, ip("fe80::1%eth0").to_s, ip("fe80::1%eth0").to_string] }
tm("zone4") { ip("1.2.3.4").zone_id }
tm("zone set") { x = ip("fe80::1"); x.zone_id = "%wlan0"; x.to_s }
t("zone set4") { x = ip("1.2.3.4"); x.zone_id = "%wlan0" }
t("zone set bad") { x = ip("fe80::1"); x.zone_id = "wlan0" }
tm("consts") { [IPAddr::IN4MASK, IPAddr::IN6MASK] }
tm("hosts") { (ip("10.0.0.0/29").to_range.to_a[1..-2]).map(&:to_s) }
tm("subnet math") { net = ip("10.20.0.0/16"); [net.to_range.first.to_s, (net.to_range.last | 0).to_s, net.to_range.last.to_i - net.to_i + 1] }
tm("each_slice") { r = ip("10.0.0.0/24").to_range; r.each_slice(100).map(&:size) }
tm("mixed") { ip("10.0.0.5").include?(ip("10.0.0.5")) }
tm("int list") { [ip("10.0.0.1").to_i, ip("::1").to_i, ip("ffff:ffff:ffff:ffff:ffff:ffff:ffff:ffff").to_i] }
tm("pack") { [ip("10.0.0.1").to_i].pack("N").unpack("C*") }
tm("json") { require "json"; [ip("10.0.0.1").to_s].to_json }
tm("case") { case "10.0.0.7" when ip("10.0.0.0/24") then :in else :out end }
tm("case2") { case ip("10.0.1.7") when ip("10.0.0.0/24") then :in else :out end }
tm("select") { %w[10.0.0.1 10.0.1.1 10.0.0.9].select { |x| ip("10.0.0.0/24").include?(x) } }
tm("frozen") { ip("1.2.3.4").frozen? }
tm("is_a") { [ip("1.2.3.4").is_a?(Comparable), IPAddr.ancestors.include?(Comparable), ip("1.2.3.4").class] }
tm("inspect6") { ip("::1").inspect }
tm("inspect6b") { ip("2001:db8::/32").inspect }
