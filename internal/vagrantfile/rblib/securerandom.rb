module SecureRandom
  class << self
    def random_bytes(n = nil)
      n = n ? n.to_i : 16
      Host.rpc("random", n)
    end
    alias bytes random_bytes

    def hex(n = nil)
      random_bytes(n).unpack("H*")[0]
    end

    def base64(n = nil)
      [random_bytes(n)].pack("m0")
    end

    def urlsafe_base64(n = nil, padding = false)
      s = base64(n).tr("+/", "-_")
      s = s.delete("=") unless padding
      s
    end

    def uuid
      b = random_bytes(16).bytes
      b[6] = (b[6] & 0x0f) | 0x40
      b[8] = (b[8] & 0x3f) | 0x80
      h = b.map { |x| format("%02x", x) }.join
      "#{h[0, 8]}-#{h[8, 4]}-#{h[12, 4]}-#{h[16, 4]}-#{h[20, 12]}"
    end
    alias uuid_v4 uuid

    def random_number(n = 0)
      case n
      when Range
        lo = n.begin
        hi = n.end
        if lo.is_a?(Float) || hi.is_a?(Float)
          return lo + (hi - lo) * random_number
        end
        hi -= 1 if n.exclude_end?
        return lo + random_number(hi - lo + 1)
      when Float
        return random_number * n
      end
      n = n.to_i
      if n <= 0
        r = random_bytes(8).unpack("C*").inject(0) { |a, b| a * 256 + b } >> 11
        return r.to_f / (1 << 53)
      end
      bits = n.to_s(2).size + 64
      bytes = (bits + 7) / 8
      v = random_bytes(bytes).unpack("C*").inject(0) { |a, b| a * 256 + b }
      v % n
    end
    alias rand random_number

    def alphanumeric(n = nil, chars: nil)
      n = n ? n.to_i : 16
      chars ||= [*"A".."Z", *"a".."z", *"0".."9"]
      Array.new(n) { chars[random_number(chars.size)] }.join
    end
  end
end

module Random::Formatter; end unless defined?(Random::Formatter)
