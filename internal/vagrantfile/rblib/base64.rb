module Base64
  module_function

  def encode64(bin)
    [bin].pack("m")
  end

  def decode64(str)
    str.unpack1("m")
  end

  def strict_encode64(bin)
    [bin].pack("m0")
  end

  def strict_decode64(str)
    raise ArgumentError, "invalid base64" unless str =~ /\A(?:[A-Za-z0-9+\/]{4})*(?:[A-Za-z0-9+\/]{2}==|[A-Za-z0-9+\/]{3}=)?\z/
    str.unpack1("m0")
  end

  def urlsafe_encode64(bin, padding: true)
    s = strict_encode64(bin).tr("+/", "-_")
    s = s.delete("=") unless padding
    s
  end

  def urlsafe_decode64(str)
    s = str.tr("-_", "+/")
    s += "=" * ((4 - s.size % 4) % 4) unless s.end_with?("=")
    strict_decode64(s)
  end
end
