module URI
  class Error < StandardError; end
  class InvalidURIError < Error; end
  class InvalidComponentError < Error; end
  class BadURIError < Error; end

  DEFAULT_PORTS = { "http" => 80, "https" => 443, "ftp" => 21, "ssh" => 22, "ws" => 80, "wss" => 443, "ldap" => 389, "ldaps" => 636 }

  class Generic
    attr_accessor :scheme, :userinfo, :host, :port, :path, :query, :fragment, :opaque

    def initialize(scheme, userinfo, host, port, registry, path, opaque, query, fragment)
      @scheme = scheme
      @userinfo = userinfo
      @host = host
      @port = port || (scheme && DEFAULT_PORTS[scheme.downcase])
      @path = path
      @opaque = opaque
      @query = query
      @fragment = fragment
    end

    def user
      @userinfo && @userinfo.split(":", 2)[0]
    end

    def password
      @userinfo && @userinfo.split(":", 2)[1]
    end

    def hostname
      @host && @host.start_with?("[") ? @host[1..-2] : @host
    end

    def default_port
      @scheme && DEFAULT_PORTS[@scheme.downcase]
    end

    def absolute?
      !@scheme.nil?
    end
    alias absolute absolute?

    def relative?
      !absolute?
    end

    def request_uri
      return nil unless @path
      @query ? "#{@path}?#{@query}" : @path
    end

    def authority
      return nil unless @host
      s = +""
      s << @userinfo << "@" if @userinfo
      s << @host
      s << ":#{@port}" if @port && @port != default_port
      s
    end

    def to_s
      s = +""
      s << @scheme << ":" if @scheme
      if @opaque
        s << @opaque
      else
        s << "//" << authority if @host
        s << @path.to_s
        s << "?" << @query if @query
      end
      s << "#" << @fragment if @fragment
      s
    end
    alias to_str to_s

    def inspect
      "#<#{self.class} #{to_s}>"
    end

    def ==(o)
      o.is_a?(Generic) && to_s == o.to_s
    end
    alias eql? ==

    def hash
      to_s.hash
    end

    def +(rel)
      merge(rel)
    end

    def merge(rel)
      rel = URI.parse(rel.to_s) unless rel.is_a?(Generic)
      return rel if rel.absolute?
      r = dup
      if rel.host
        r.host = rel.host
        r.port = rel.port
        r.userinfo = rel.userinfo
        r.path = rel.path
        r.query = rel.query
      elsif rel.path.to_s.empty?
        r.query = rel.query if rel.query
      else
        if rel.path.start_with?("/")
          r.path = rel.path
        else
          base = (@path || "").sub(/[^\/]*\z/, "")
          r.path = URI.__normalize_path(base + rel.path)
        end
        r.query = rel.query
      end
      r.fragment = rel.fragment
      r
    end

    def route_to(*)
      Host.missing!("URI#route_to")
    end

    def normalize
      u = dup
      u.scheme = u.scheme.downcase if u.scheme
      u.host = u.host.downcase if u.host
      u.path = "/" if u.path.to_s.empty? && u.host
      u
    end
  end

  class HTTP < Generic; end
  class HTTPS < HTTP; end
  class FTP < Generic; end
  class File < Generic; end
  class MailTo < Generic; end
  class LDAP < Generic; end
  class WS < Generic; end
  class WSS < WS; end

  SCHEMES = { "http" => HTTP, "https" => HTTPS, "ftp" => FTP, "file" => File, "mailto" => MailTo, "ldap" => LDAP, "ws" => WS, "wss" => WSS }

  RFC3986_URI = %r{\A(?:([A-Za-z][A-Za-z0-9+.\-]*):)?(?://([^/?#]*))?([^?#]*)(?:\?([^#]*))?(?:#(.*))?\z}m

  def self.parse(str)
    str = str.to_s
    raise InvalidURIError, "bad URI (is not URI?): #{str.inspect}" if str =~ /[\s<>"{}|\\^`]/ || str.include?("\0")
    m = RFC3986_URI.match(str) or raise InvalidURIError, "bad URI (is not URI?): #{str.inspect}"
    scheme, auth, path, query, fragment = m[1], m[2], m[3], m[4], m[5]
    userinfo = host = port = nil
    if auth
      if auth.include?("@")
        userinfo, auth = auth.split("@", 2)
      end
      if auth =~ /\A(\[[^\]]*\]|[^:]*)(?::(\d*))?\z/
        host = $1
        port = $2 && !$2.empty? ? $2.to_i : nil
      else
        raise InvalidURIError, "bad URI (is not URI?): #{str.inspect}"
      end
    end
    opaque = nil
    if scheme && auth.nil? && !path.start_with?("/") && !path.empty?
      opaque = path + (query ? "?#{query}" : "")
      path = nil
      query = nil
    end
    klass = scheme ? (SCHEMES[scheme.downcase] || Generic) : Generic
    klass.new(scheme, userinfo, host, port, nil, path, opaque, query, fragment)
  end

  def self.join(*strs)
    strs.map { |s| s.is_a?(Generic) ? s : parse(s.to_s) }.inject { |a, b| a.merge(b) }
  end

  def self.split(str)
    u = parse(str)
    [u.scheme, u.userinfo, u.host, u.port && u.port.to_s, nil, u.path, u.opaque, u.query, u.fragment]
  end

  def self.extract(str, schemes = nil)
    str.scan(%r{[A-Za-z][A-Za-z0-9+.\-]*://[^\s<>"]+})
  end

  def self.__normalize_path(p)
    segs = []
    p.split("/", -1).each do |s|
      case s
      when "." then next
      when ".." then segs.pop if segs.size > 1
      else segs << s
      end
    end
    segs.join("/")
  end

  def self.encode_www_form_component(s, enc = nil)
    s.to_s.b.gsub(/[^*\-.0-9A-Z_a-z]/) { |c| c == " " ? "+" : format("%%%02X", c.ord) }.force_encoding("UTF-8")
  end

  def self.decode_www_form_component(s, enc = nil)
    s.to_s.tr("+", " ").gsub(/%([0-9a-fA-F]{2})/) { $1.hex.chr }.force_encoding("UTF-8")
  end

  def self.encode_uri_component(s, enc = nil)
    s.to_s.b.gsub(/[^*\-.0-9A-Z_a-z]/) { |c| format("%%%02X", c.ord) }.force_encoding("UTF-8")
  end

  def self.decode_uri_component(s, enc = nil)
    s.to_s.gsub(/%([0-9a-fA-F]{2})/) { $1.hex.chr }.force_encoding("UTF-8")
  end

  def self.encode_www_form(enum, enc = nil)
    enum.map do |k, v|
      if v.nil?
        encode_www_form_component(k)
      elsif v.__native_respond_to?(:to_ary)
        v.to_ary.map { |w| encode_www_form_component(k) + (w.nil? ? "" : "=" + encode_www_form_component(w)) }.join("&")
      else
        encode_www_form_component(k) + "=" + encode_www_form_component(v)
      end
    end.join("&")
  end

  def self.decode_www_form(str, enc = nil, separator: "&", use__charset_: false, isindex: false)
    return [] if str.to_s.empty?
    str.split(separator).map do |kv|
      k, v = kv.split("=", 2)
      [decode_www_form_component(k), decode_www_form_component(v || "")]
    end
  end

  def self.regexp(schemes = nil)
    %r{[A-Za-z][A-Za-z0-9+.\-]*://[^\s<>"]+}
  end

  def self.scheme_list
    SCHEMES.map { |k, v| [k.upcase, v] }.to_h
  end

  def self.open(*)
    Host.missing!("URI.open")
  end

  module Escape; end
  module RFC2396_REGEXP; end
end

module Kernel
  def URI(s)
    s.is_a?(URI::Generic) ? s : URI.parse(s)
  end
  module_function :URI
end
