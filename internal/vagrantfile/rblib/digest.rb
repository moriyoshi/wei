module Digest
  class Base
    def self.hexdigest(s)
      new.update(s).hexdigest
    end

    def self.digest(s)
      new.update(s).digest
    end

    def self.base64digest(s)
      new.update(s).base64digest
    end

    def self.file(path)
      new.update(File.binread(path))
    end

    def initialize
      @buf = +""
    end

    def update(s)
      @buf << s.to_s
      self
    end
    alias << update

    def reset
      @buf = +""
      self
    end

    def digest(s = nil)
      return self.class.digest(s) if s
      Host.rpc("digest", self.class::ALGO, @buf)
    end

    def hexdigest(s = nil)
      return self.class.hexdigest(s) if s
      digest.unpack("H*")[0]
    end
    alias to_s hexdigest

    def base64digest(s = nil)
      [digest(s)].pack("m0")
    end

    def ==(other)
      other.is_a?(String) ? hexdigest == other : (other.__native_respond_to?(:hexdigest) && hexdigest == other.hexdigest)
    end

    def inspect
      "#<#{self.class}: #{hexdigest}>"
    end
  end

  class MD5 < Base; ALGO = "md5"; end
  class SHA1 < Base; ALGO = "sha1"; end
  class SHA256 < Base; ALGO = "sha256"; end
  class SHA384 < Base; ALGO = "sha384"; end
  class SHA512 < Base; ALGO = "sha512"; end

  def self.hexencode(s)
    s.unpack("H*")[0]
  end

  class SHA2 < Base
    def initialize(bits = 256)
      super()
      @algo = "sha#{bits}"
    end

    def digest(s = nil)
      Host.rpc("digest", @algo, @buf)
    end
  end
end
