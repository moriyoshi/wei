# JSON for the built-in Ruby: parsing is done by Go, generating is here.

module JSON
  class JSONError < StandardError; end
  class ParserError < JSONError; end
  class NestingError < ParserError; end
  class GeneratorError < JSONError
    attr_reader :invalid_object
  end
  UnparserError = GeneratorError
  VERSION = "2.9.1"

  ESC = { "\"" => "\\\"", "\\" => "\\\\", "\n" => "\\n", "\r" => "\\r", "\t" => "\\t", "\b" => "\\b", "\f" => "\\f" }

  class State
    attr_accessor :indent, :space, :space_before, :object_nl, :array_nl, :allow_nan, :max_nesting, :ascii_only, :script_safe

    def initialize(opts = {})
      @indent = opts[:indent] || ""
      @space = opts[:space] || ""
      @space_before = opts[:space_before] || ""
      @object_nl = opts[:object_nl] || ""
      @array_nl = opts[:array_nl] || ""
      @allow_nan = opts[:allow_nan] || false
      @max_nesting = opts.key?(:max_nesting) ? (opts[:max_nesting] || 0) : 100
      @ascii_only = opts[:ascii_only] || false
      @script_safe = opts[:script_safe] || opts[:escape_slash] || false
    end

    def generate(obj)
      gen(obj, 0)
    end

    def gen(obj, depth)
      case obj
      when nil then "null"
      when true then "true"
      when false then "false"
      when String then str(obj)
      when Symbol then str(obj.to_s)
      when Integer then obj.to_s
      when Float
        if obj.nan? || obj.infinite?
          raise GeneratorError, "#{obj} not allowed in JSON" unless @allow_nan
          obj.nan? ? "NaN" : (obj > 0 ? "Infinity" : "-Infinity")
        else
          obj.to_s
        end
      when Hash
        depth += 1
        raise NestingError, "nesting of #{depth} is too deep" if @max_nesting > 0 && depth > @max_nesting
        return "{}" if obj.empty?
        pad = @indent * depth
        items = obj.map { |k, v| pad + str(k.to_s) + @space_before + ":" + @space + gen(v, depth) }
        "{" + @object_nl + items.join("," + @object_nl) + @object_nl + (@indent * (depth - 1)) + "}"
      when Array
        depth += 1
        raise NestingError, "nesting of #{depth} is too deep" if @max_nesting > 0 && depth > @max_nesting
        return "[]" if obj.empty?
        pad = @indent * depth
        items = obj.map { |v| pad + gen(v, depth) }
        "[" + @array_nl + items.join("," + @array_nl) + @array_nl + (@indent * (depth - 1)) + "]"
      else
        if obj.__native_respond_to?(:to_json) && obj.method(:to_json).owner != Object && obj.method(:to_json).owner != Kernel
          obj.to_json(self)
        elsif obj.__native_respond_to?(:to_h) && obj.is_a?(Struct)
          str(obj.to_s)
        else
          str(obj.to_s)
        end
      end
    end

    def str(s)
      s = s.to_s
      s = s.dup.force_encoding("UTF-8") if s.encoding == Encoding::BINARY
      unless s.valid_encoding?
        raise GeneratorError, "source sequence is illegal/malformed utf-8"
      end
      r = s.gsub(/["\\\x00-\x1f]/) { |c| ESC[c] || format("\\u%04x", c.ord) }
      r = r.gsub("/", "\\/") if @script_safe
      if @ascii_only
        r = r.each_char.map do |c|
          o = c.ord
          if o < 128
            c
          elsif o < 0x10000
            format("\\u%04x", o)
          else
            o -= 0x10000
            format("\\u%04x\\u%04x", 0xd800 + (o >> 10), 0xdc00 + (o & 0x3ff))
          end
        end.join
      end
      ("\"" + r + "\"").force_encoding("UTF-8")
    end
  end

  class << self
    def parse(src, opts = nil, **kw)
      opts = (opts || {}).merge(kw)
      Host.missing!("JSON.parse with object_class, array_class or create_additions") if opts[:object_class] || opts[:array_class] || opts[:create_additions] || opts[:decimal_class]
      Host.missing!("JSON.parse of NaN or Infinity") if opts[:allow_nan] && src.is_a?(String) && src =~ /NaN|Infinity/
      src = src.to_str if !src.is_a?(String) && src.__native_respond_to?(:to_str)
      raise TypeError, "no implicit conversion of #{src.class} into String" unless src.is_a?(String)
      Host.rpc("json_parse", src, "symbolize_names" => opts[:symbolize_names] ? true : false,
               "max_nesting" => opts.key?(:max_nesting) ? (opts[:max_nesting] || false) : 100, "allow_nan" => opts[:allow_nan] ? true : false)
    end

    def parse!(src, opts = nil, **kw)
      parse(src, opts, **kw)
    end

    def load(src, proc = nil, opts = {})
      src = src.read if src.__native_respond_to?(:read)
      return nil if src.nil? || src.to_s.strip.empty?
      r = parse(src, { allow_nan: true }.merge(opts))
      proc.call(r) if proc
      r
    end

    def load_file(path, opts = {})
      parse(File.read(path), opts)
    end

    def load_file!(path, opts = {})
      load_file(path, opts)
    end

    def generate(obj, opts = nil)
      State.new(opts || {}).generate(obj)
    end
    alias unparse generate
    alias fast_generate generate

    def pretty_generate(obj, opts = nil)
      o = { indent: "  ", space: " ", object_nl: "\n", array_nl: "\n" }
      o = o.merge(opts) if opts
      State.new(o).generate(obj)
    end

    def dump(obj, io = nil, limit = nil)
      s = State.new(allow_nan: true, max_nesting: false).generate(obj)
      if io.__native_respond_to?(:write)
        io.write(s)
        io
      else
        s
      end
    end

    def [](obj, opts = {})
      obj.is_a?(String) ? parse(obj, opts) : generate(obj, opts)
    end
  end
end

class Object
  def to_json(*a)
    JSON::State.new.str(to_s)
  end
end

[NilClass, TrueClass, FalseClass, String, Symbol, Integer, Float, Hash, Array].each do |c|
  c.class_eval do
    def to_json(state = nil, *)
      st = state.is_a?(JSON::State) ? state : JSON::State.new(state.is_a?(Hash) ? state : {})
      st.generate(self)
    end
  end
end

module Kernel
  def JSON(obj, *args)
    obj.is_a?(String) ? JSON.parse(obj, *args) : JSON.generate(obj, *args)
  end

  def j(*objs)
    objs.each { |o| puts JSON.generate(o) }
    nil
  end

  def jj(*objs)
    objs.each { |o| puts JSON.pretty_generate(o) }
    nil
  end
end
