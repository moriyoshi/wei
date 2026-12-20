# IPAddr: IPv4 and IPv6 addresses and networks. Written from the documentation of Ruby's ipaddr
# library (the methods, their results and the error classes), not from its source.
require "socket"

class IPAddr
  include Comparable

  IN4MASK = 0xffffffff
  IN6MASK = 0xffffffffffffffffffffffffffffffff
  IN6FORMAT = (["%.4x"] * 8).join(":")

  class Error < ArgumentError; end
  class InvalidAddressError < Error; end
  class AddressFamilyError < Error; end
  class InvalidPrefixError < InvalidAddressError; end

  attr_reader :family

  def self.new_ntoh(addr)
    new(ntop(addr))
  end

  def self.ntop(addr)
    addr = addr.to_s.b
    case addr.bytesize
    when 4
      addr.bytes.join(".")
    when 16
      addr.unpack("n8").map { |x| "%.4x" % x }.join(":")
    else
      raise AddressFamilyError, "unsupported address family"
    end
  end

  def initialize(addr = "::", family = Socket::AF_UNSPEC)
    @zone_id = nil
    @family = nil
    unless addr.is_a?(String)
      unless family == Socket::AF_INET || family == Socket::AF_INET6
        raise AddressFamilyError, "address family must be specified"
      end
      @family = family
      __set(addr.to_i)
      @mask_addr = family == Socket::AF_INET ? IN4MASK : IN6MASK
      return
    end
    prefix, prefixlen = addr.split("/", 2)
    prefix ||= ""
    if prefix =~ /\A\[(.*)\]\z/
      prefix = $1
      family = Socket::AF_INET6
    end
    if prefix =~ /\A(.*)(%\w+)\z/
      prefix = $1
      @zone_id = $2
    end
    @addr = nil
    begin
      if family == Socket::AF_UNSPEC || family == Socket::AF_INET
        if (v = parse4(prefix))
          @addr = v
          @family = Socket::AF_INET
        end
      end
      if @addr.nil? && (family == Socket::AF_UNSPEC || family == Socket::AF_INET6)
        @addr = parse6(prefix)
        @family = Socket::AF_INET6
      end
      raise AddressFamilyError, "address family mismatch" if family != Socket::AF_UNSPEC && @family != family
      raise InvalidAddressError, "invalid address" if @addr.nil?
    rescue InvalidAddressError => e
      raise e.class, "#{e.message}: "
    end
    @mask_addr = @family == Socket::AF_INET ? IN4MASK : IN6MASK
    if prefixlen
      __apply_mask(prefixlen, true)
    end
  end

  def zone_id
    raise InvalidAddressError, "not an IPv6 address" unless ipv6?
    @zone_id
  end

  def zone_id=(id)
    raise InvalidAddressError, "not an IPv6 address" unless ipv6?
    raise InvalidAddressError, "invalid zone identifier for address" unless id.is_a?(String) && id =~ /\A%\w+\z/
    @zone_id = id
  end

  def ipv4?
    @family == Socket::AF_INET
  end

  def ipv6?
    @family == Socket::AF_INET6
  end

  def to_i
    @addr
  end

  def to_s
    return fmt4(@addr) if ipv4?
    s = compress6(groups6(@addr))
    @zone_id ? "#{s}#{@zone_id}" : s
  end

  def to_string
    return fmt4(@addr) if ipv4?
    s = groups6(@addr).map { |g| "%.4x" % g }.join(":")
    @zone_id ? "#{s}#{@zone_id}" : s
  end

  def inspect
    af = ipv4? ? "IPv4" : "IPv6"
    mask = ipv4? ? fmt4(@mask_addr) : groups6(@mask_addr).map { |g| "%.4x" % g }.join(":")
    "#<#{self.class}: #{af}:#{to_string}/#{mask}>"
  end

  def hton
    if ipv4?
      [@addr].pack("N").b
    else
      (0..7).map { |i| (@addr >> (112 - 16 * i)) & 0xffff }.pack("n8").b
    end
  end

  def netmask
    ipv4? ? fmt4(@mask_addr) : groups6(@mask_addr).map { |g| "%.4x" % g }.join(":")
  end

  def prefix
    full = ipv4? ? IN4MASK : IN6MASK
    bits = ipv4? ? 32 : 128
    n = full ^ @mask_addr
    while n > 0
      n >>= 1
      bits -= 1
    end
    bits
  end

  def prefix=(prefix)
    case prefix
    when Integer
      mask!(prefix)
    else
      raise InvalidPrefixError, "prefix must be an integer"
    end
  end

  def to_range
    first = @addr & @mask_addr
    last = @addr | ((ipv4? ? IN4MASK : IN6MASK) ^ @mask_addr)
    self.class.new(first, @family)..self.class.new(last, @family)
  end

  def include?(other)
    other = coerce_other(other)
    return false unless other.family == family
    first = @addr & @mask_addr
    last = @addr | ((ipv4? ? IN4MASK : IN6MASK) ^ @mask_addr)
    o_first = other.to_i & other.__mask_addr
    o_last = other.to_i | ((other.ipv4? ? IN4MASK : IN6MASK) ^ other.__mask_addr)
    first <= o_first && last >= o_last
  end
  alias === include?

  def succ
    clone.__set(@addr + 1)
  end

  def |(other)
    clone.__set(@addr | coerce_other(other).to_i)
  end

  def &(other)
    clone.__set(@addr & coerce_other(other).to_i)
  end

  def ~
    clone.__set(addr_mask(~@addr))
  end

  def <<(num)
    clone.__set(addr_mask(@addr << num))
  end

  def >>(num)
    clone.__set(addr_mask(@addr >> num))
  end

  def mask(prefixlen)
    clone.mask!(prefixlen)
  end

  def mask!(mask)
    __apply_mask(mask, false)
    self
  end

  def <=>(other)
    other = coerce_other(other)
  rescue StandardError
    nil
  else
    @family == other.family ? @addr <=> other.to_i : nil
  end

  def ==(other)
    other = coerce_other(other)
  rescue StandardError
    false
  else
    @family == other.family && @addr == other.to_i
  end

  def eql?(other)
    self.class == other.class && @family == other.family && @addr == other.to_i
  end

  def hash
    [@addr, @mask_addr, @family].hash
  end

  def ipv4_mapped
    raise InvalidAddressError, "not an IPv4 address: #{@addr}" unless ipv4?
    clone.__set6(@addr | 0xffff00000000)
  end

  def ipv4_compat
    raise InvalidAddressError, "not an IPv4 address: #{@addr}" unless ipv4?
    clone.__set6(@addr)
  end

  def ipv4_mapped?
    ipv6? && (@addr >> 32) == 0xffff
  end

  def ipv4_compat?
    ipv6? && (@addr >> 32) == 0 && @addr > 1
  end

  def native
    return self unless ipv4_mapped? || ipv4_compat?
    self.class.new(@addr & IN4MASK, Socket::AF_INET)
  end

  def loopback?
    if ipv4?
      (@addr & 0xff000000) == 0x7f000000
    elsif ipv4_mapped?
      (@addr & 0xff000000) == 0x7f000000
    else
      @addr == 1
    end
  end

  def private?
    if ipv4?
      (@addr & 0xff000000) == 0x0a000000 || (@addr & 0xfff00000) == 0xac100000 || (@addr & 0xffff0000) == 0xc0a80000
    elsif ipv4_mapped?
      a = @addr & IN4MASK
      (a & 0xff000000) == 0x0a000000 || (a & 0xfff00000) == 0xac100000 || (a & 0xffff0000) == 0xc0a80000
    else
      (@addr & 0xfe00_0000_0000_0000_0000_0000_0000_0000) == 0xfc00_0000_0000_0000_0000_0000_0000_0000
    end
  end

  def link_local?
    if ipv4?
      (@addr & 0xffff0000) == 0xa9fe0000
    elsif ipv4_mapped?
      ((@addr & IN4MASK) & 0xffff0000) == 0xa9fe0000
    else
      (@addr & 0xffc0_0000_0000_0000_0000_0000_0000_0000) == 0xfe80_0000_0000_0000_0000_0000_0000_0000
    end
  end

  def reverse
    ipv4? ? fmt4(@addr).split(".").reverse.join(".") + ".in-addr.arpa" : ip6_arpa
  end

  def ip6_arpa
    raise InvalidAddressError, "not an IPv6 address: #{@addr}" unless ipv6?
    @addr.to_s(16).rjust(32, "0").chars.reverse.join(".") + ".ip6.arpa"
  end

  def ip6_int
    raise InvalidAddressError, "not an IPv6 address: #{@addr}" unless ipv6?
    @addr.to_s(16).rjust(32, "0").chars.reverse.join(".") + ".ip6.int"
  end

  def to_json(*args)
    to_s.to_json(*args)
  end

  protected

  def __mask_addr
    @mask_addr
  end

  def __set(addr)
    limit = ipv4? ? IN4MASK : IN6MASK
    raise InvalidAddressError, "invalid address: #{addr}" if addr < 0 || addr > limit
    @addr = addr
    self
  end

  def __set6(addr)
    @addr = addr
    @family = Socket::AF_INET6
    @mask_addr = IN6MASK
    self
  end

  private

  def coerce_other(other)
    case other
    when IPAddr then other
    when String then self.class.new(other)
    else self.class.new(other, @family)
    end
  end

  def addr_mask(addr)
    addr & (ipv4? ? IN4MASK : IN6MASK)
  end

  def __apply_mask(mask, from_new)
    bits = ipv4? ? 32 : 128
    limit = ipv4? ? IN4MASK : IN6MASK
    if mask.is_a?(String) && mask !~ /\A\d+\z/
      m = IPAddr.new(mask)
      raise InvalidPrefixError, from_new ? "invalid mask #{mask}" : "address family is not same" unless m.family == family
      n = m.to_i
      inv = limit ^ n
      raise InvalidPrefixError, "invalid mask #{mask}" if (inv & (inv + 1)) != 0
      @mask_addr = n
    else
      n = mask.is_a?(String) ? mask.to_i : mask
      raise InvalidPrefixError, "invalid length" unless n.is_a?(Integer) && n >= 0 && n <= bits
      @mask_addr = (limit >> (bits - n)) << (bits - n)
    end
    @addr &= @mask_addr
  end

  def fmt4(n)
    [(n >> 24) & 255, (n >> 16) & 255, (n >> 8) & 255, n & 255].join(".")
  end

  def groups6(n)
    (0..7).map { |i| (n >> (112 - 16 * i)) & 0xffff }
  end

  # The short form: the first longest run of two or more zero groups becomes "::", and the
  # addresses of IPv4 in IPv6 end in dotted decimal.
  def compress6(g)
    best = nil
    i = 0
    while i < 8
      if g[i] == 0
        j = i
        j += 1 while j < 8 && g[j] == 0
        best = [i, j - i] if j - i >= 2 && (best.nil? || j - i > best[1])
        i = j
      else
        i += 1
      end
    end
    hex = g.map { |x| x.to_s(16) }
    s = if best
      head = hex[0, best[0]].join(":")
      tail = hex[best[0] + best[1]..-1].join(":")
      "#{head}::#{tail}"
    else
      hex.join(":")
    end
    # a compatible or mapped IPv4 address ends in dotted decimal: ::1.2.3.4, ::ffff:1.2.3.4
    if s =~ /\A::(ffff:)?([0-9a-f]{1,4}):([0-9a-f]{1,4})\z/
      a = $2.hex
      b = $3.hex
      s = "::%s%d.%d.%d.%d" % [$1, a >> 8, a & 255, b >> 8, b & 255]
    end
    s
  end

  def parse4(s)
    return nil unless s =~ /\A(\d+)\.(\d+)\.(\d+)\.(\d+)\z/
    n = 0
    [$1, $2, $3, $4].each do |p|
      raise InvalidAddressError, "zero-filled number in IPv4 address is ambiguous" if p.size > 1 && p.start_with?("0")
      v = p.to_i
      raise InvalidAddressError, "invalid address" if v > 255
      n = (n << 8) | v
    end
    n
  end

  def parse6(s)
    raise InvalidAddressError, "invalid address" if s.empty? || s =~ /[^0-9a-fA-F:.]/
    tail = nil
    if s.include?(".")
      i = s.rindex(":")
      raise InvalidAddressError, "invalid address" unless i
      v4 = parse4(s[i + 1..-1])
      raise InvalidAddressError, "invalid address" unless v4
      tail = [v4 >> 16, v4 & 0xffff]
      s = s[0..i] + "0:0"
      s = s.sub(/:0:0\z/, ":0:0")
    end
    raise InvalidAddressError, "invalid address" if s.scan("::").size > 1 || s.include?(":::")
    if s.include?("::")
      left, right = s.split("::", 2)
      l = left.to_s.empty? ? [] : left.split(":", -1)
      r = right.to_s.empty? ? [] : right.split(":", -1)
      raise InvalidAddressError, "invalid address" if l.size + r.size > 7
      groups = l + ["0"] * (8 - l.size - r.size) + r
    else
      groups = s.split(":", -1)
    end
    raise InvalidAddressError, "invalid address" unless groups.size == 8
    nums = groups.map do |x|
      raise InvalidAddressError, "invalid address" unless x =~ /\A[0-9a-fA-F]{1,4}\z/
      x.hex
    end
    nums[6], nums[7] = tail if tail
    nums.inject(0) { |a, x| (a << 16) | x }
  end
end
