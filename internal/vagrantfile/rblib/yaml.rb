# YAML (Psych) for the built-in Ruby: loading is done by Go (internal/vagrantfile/yaml.go) with
# Psych's rules for what a plain scalar is; dumping is written here after Psych's rules
# for the style of each scalar.

module Psych
  VERSION = "5.2.2"
  LIBYAML_VERSION = "0.2.5"

  class Exception < ::RuntimeError; end
  class BadAlias < Exception; end

  class AliasesNotEnabled < BadAlias
    def initialize(msg = "Alias parsing was not enabled. To enable it, pass `aliases: true` to `Psych::load` or `Psych::safe_load`.")
      super
    end
  end

  class AnchorNotDefined < BadAlias; end

  class DisallowedClass < Exception
    def initialize(action_or_msg = nil, klass_name = nil)
      if klass_name
        super("Tried to #{action_or_msg} unspecified class: #{klass_name}")
      else
        super(action_or_msg)
      end
    end
  end

  class SyntaxError < Exception
    attr_reader :file, :line, :column, :offset, :problem, :context

    def initialize(file = nil, line = nil, col = nil, offset = nil, problem = nil, context = nil)
      if line.nil? && col.nil? && offset.nil?
        super(file)
      else
        err = [problem, context].compact.join(" ")
        super("(%s): %s at line %d column %d" % [file || "<unknown>", err, line, col])
      end
      @file = file
      @line = line
      @column = col
    end
  end

  class << self
    def __load(yaml, permitted, aliases, symbolize, filename, fallback, all, unsafe)
      yaml = yaml.read if yaml.__native_respond_to?(:read)
      raise TypeError, "no implicit conversion of #{yaml.class} into String" unless yaml.is_a?(String)
      names = permitted.map { |c| c.is_a?(Module) ? c.name : c.to_s }
      r = Host.rpc("yaml_load", yaml, "permitted" => names, "aliases" => aliases, "symbolize_names" => symbolize,
                   "filename" => filename, "all" => all, "unsafe" => unsafe)
      return r if all
      found, value = r
      found ? value : fallback
    end

    def load(yaml, permitted_classes: [Symbol], permitted_symbols: [], aliases: false, filename: nil, fallback: nil,
             symbolize_names: false, freeze: false, strict_integer: false)
      v = __load(yaml, permitted_classes, aliases, symbolize_names, filename, fallback, false, false)
      freeze ? __freeze(v) : v
    end

    def safe_load(yaml, permitted_classes: [], permitted_symbols: [], aliases: false, filename: nil, fallback: nil,
                  symbolize_names: false, freeze: false, strict_integer: false)
      v = __load(yaml, permitted_classes, aliases, symbolize_names, filename, fallback, false, false)
      freeze ? __freeze(v) : v
    end

    def unsafe_load(yaml, filename: nil, fallback: false, symbolize_names: false, freeze: false, strict_integer: false)
      v = __load(yaml, [], true, symbolize_names, filename, fallback, false, true)
      freeze ? __freeze(v) : v
    end

    def __freeze(v)
      case v
      when Array then v.each { |x| __freeze(x) }
      when Hash then v.each { |k, x| __freeze(k); __freeze(x) }
      end
      v.freeze
    end

    def load_stream(yaml, filename: nil, fallback: [], **kw, &blk)
      docs = __load(yaml, [Symbol], false, false, filename, fallback, true, false)
      return docs.each(&blk) if blk
      docs
    end

    def __read(path)
      File.open(path, "r") { |f| f.read }
    end

    def load_file(path, **kw)
      load(__read(path), filename: path, **kw)
    end

    def safe_load_file(path, **kw)
      safe_load(__read(path), filename: path, **kw)
    end

    def unsafe_load_file(path, **kw)
      unsafe_load(__read(path), filename: path, **kw)
    end

    def dump(o, io = nil, options = {})
      if io.is_a?(Hash)
        options = io
        io = nil
      end
      s = Emitter.new(options).document(o)
      if io
        io.write(s)
        io
      else
        s
      end
    end

    def safe_dump(o, io = nil, options = {})
      dump(o, io, options)
    end

    def dump_stream(*objs)
      objs.map { |o| dump(o) }.join
    end

    def to_json(o)
      JSON.generate(o)
    end
  end

  # The emitter: the style of a scalar is chosen as Psych does (visit_String) and then as libyaml does.
  class Emitter
    def initialize(options)
      @indent = options[:indentation] || 2
      @header = options.key?(:header) ? options[:header] : false
    end

    def document(o)
      out = +"---"
      if collection?(o) && !empty_collection?(o)
        out << "\n"
        node(o, 0, out, false)
      else
        @col = 4
        s = scalar(o, true)
        if s.empty?
          out << "\n"
        elsif s.start_with?("|")
          head, *rest = s.split("\n", -1)
          out << " " << head << "\n"
          rest.each { |l| out << (l.empty? ? "" : " " * @indent + l) << "\n" }
        else
          out << " " << s << "\n"
        end
      end
      out
    end

    private

    def collection?(o)
      o.is_a?(Array) || o.is_a?(Hash)
    end

    def empty_collection?(o)
      o.__native_respond_to?(:empty?) && o.empty?
    end

    # Writes a collection at an indentation; `inline` is true when its first line continues the line of a "- ".
    def node(o, ind, out, inline)
      pad = " " * ind
      case o
      when Hash
        first = true
        o.each do |k, v|
          out << pad unless first && inline
          first = false
          key = scalar_key(k)
          out << key << ":"
          @col = ind + key.size + 2
          value(v, ind, out, true)
        end
      when Array
        first = true
        o.each do |v|
          out << pad unless first && inline
          first = false
          out << "-"
          @col = ind + 2
          value(v, ind, out, false)
        end
      end
    end

    # After "key:" or "-".
    def value(v, ind, out, in_map)
      if v.is_a?(Hash) && !v.empty?
        if in_map
          out << "\n"
          node(v, ind + @indent, out, false)
        else
          out << " "
          node(v, ind + @indent, out, true)
        end
      elsif v.is_a?(Array) && !v.empty?
        if in_map
          out << "\n"
          node(v, ind, out, false)
        else
          out << " "
          node(v, ind + @indent, out, true)
        end
      else
        s = scalar(v, false, ind)
        if s.empty?
          out << "\n"
        elsif s.start_with?("|")
          head, *rest = s.split("\n", -1)
          out << " " << head << "\n"
          rest.each { |l| out << (l.empty? ? "" : " " * (ind + @indent) + l) << "\n" }
        else
          out << " " << s << "\n"
        end
      end
    end

    def scalar_key(k)
      return "! ''" if k.nil?
      s = scalar(k, false)
      s = "''" if s.empty? && !k.nil?
      s
    end

    def empty_for(o)
      o.is_a?(Hash) ? "{}" : "[]"
    end

    def scalar(o, top, ind = 0)
      case o
      when nil then ""
      when true then "true"
      when false then "false"
      when Integer then o.to_s
      when Float
        if o.nan? then ".nan"
        elsif o.infinite? then o > 0 ? ".inf" : "-.inf"
        else o.to_s
        end
      when Symbol then symbol(o)
      when String then string(o, top, ind)
      when Array then "[]"
      when Hash then "{}"
      else
        Host.missing!("YAML dump of #{o.class}")
      end
    end

    def symbol(o)
      s = o.to_s
      return "! ''" if s.empty?
      t = ":" + s
      plain_ok?(t) ? t : single(t)
    end

    # Psych's visit_String, then libyaml's choice of the final style.
    def string(o, top, ind = 0)
      if o.bytes.any? { |b| b > 127 } && !o.valid_encoding? || o.encoding == Encoding::ASCII_8BIT && o.bytes.any? { |b| b > 127 }
        Host.missing!("YAML dump of a binary String")
      end
      return literal(o) if o =~ /\n(?!\Z)/
      return double(o) if o == "y" || o == "Y" || o == "n" || o == "N"
      return "!!str '<<'" if o == "<<"
      return fold(double(o), ind, "\"") if !o.empty? && !o.include?('"') && !word_start?(o)
      if resolves_to_non_string?(o) || o =~ /\A0[0-7]*[89]/
        return fold(single(o, ind), ind, "'")
      end
      return fold(o, ind, "") if plain_ok?(o)
      return single(o, ind) if o.end_with?("\n") && !o.chomp("\n").include?("\n") && !special?(o.chomp("\n"))
      return double(o) if o.include?("\n") || special?(o)
      fold(single(o, ind), ind, "'")
    end

    # libyaml breaks a long line at the first space after the 80th column.
    def fold(s, ind, quote)
      return s if s.size <= 80 || !s.include?(" ") || s.include?("\n")
      Host.missing!("YAML dump of a long double-quoted String") if quote == "\""
      col = @col || 0
      out = +""
      first = true
      s.split(" ", -1).each_with_index do |w, i|
        if i > 0
          if col > 80 && !w.empty?
            out << "\n" << " " * (ind + @indent)
            col = ind + @indent
          else
            out << " "
            col += 1
          end
        end
        out << w
        col += w.size
      end
      out
    end

    # [[:word:]] of the first character.
    def word_start?(o)
      c = o[0]
      return c =~ /\A\w\z/ ? true : false if c.ord < 128
      Host.rpc("is_word", c)
    end

    def special?(o)
      o.bytes.any? { |b| (b < 0x20 && b != 10) || b == 0x7f }
    end

    # Would Psych's scalar scanner read the plain scalar as something that is not a String?
    def resolves_to_non_string?(o)
      !Host.rpc("yaml_tokenize", o)
    end

    # libyaml: whether the plain style is allowed for this text in block context.
    def plain_ok?(s)
      return false if s.empty?
      return false if s =~ /\A\s|\s\z/
      return false if s.include?("\n")
      return false if s =~ /\A[-?:](\s|\z)/ && true
      return false if s =~ /\A[,\[\]{}#&*!|>'"%@`]/
      return false if s.include?(": ") || s.include?(" #") || s.end_with?(":")
      return false if s =~ /\A---|\A\.\.\./
      return false if special?(s)
      true
    end

    def single(s, ind = 0)
      if s.end_with?("\n") && !s.chomp("\n").include?("\n") && !special?(s.chomp("\n"))
        # libyaml writes the break as a blank line and indents the closing quote
        return "'" + s.chomp("\n").gsub("'", "''") + "\n\n" + " " * (ind + @indent) + "'"
      end
      return double(s) if s.include?("\n") || special?(s)
      "'" + s.gsub("'", "''") + "'"
    end

    ESCAPES = { "\\" => "\\\\", "\"" => "\\\"", "\n" => "\\n", "\t" => "\\t", "\r" => "\\r", "\e" => "\\e", "\0" => "\\0",
                "\a" => "\\a", "\b" => "\\b", "\v" => "\\v", "\f" => "\\f" }

    def double(s)
      r = s.each_char.map do |c|
        if ESCAPES.key?(c)
          ESCAPES[c]
        elsif c.ord < 0x20 || c.ord == 0x7f
          format("\\x%02X", c.ord)
        else
          c
        end
      end.join
      "\"" + r + "\""
    end

    # The header and the lines of a literal block scalar, without the final newline.
    def literal(o)
      return double(o) if special?(o) || o =~ /[ \t]\n/ || o =~ /[ \t]\z/
      chomp = o.end_with?("\n\n") ? "+" : (o.end_with?("\n") ? "" : "-")
      body = chomp == "+" ? o.sub(/\n\z/, "") : (chomp == "" ? o.chomp("\n") : o)
      ind = o =~ /\A[ \t]/ ? @indent.to_s : ""
      "|" + ind + chomp + "\n" + body
    end
  end
end

YAML = Psych unless defined?(YAML)

class Object
  def to_yaml(options = {})
    Psych.dump(self, options)
  end
end

module Kernel
  def y(*objs)
    objs.each { |o| puts Psych.dump(o) }
  end
end
