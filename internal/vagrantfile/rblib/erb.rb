class ERB
  VERSION = "4.0.4"

  module Util
    HTML_ESC = { "&" => "&amp;", "<" => "&lt;", ">" => "&gt;", "\"" => "&quot;", "'" => "&#39;" }

    def html_escape(s)
      s.to_s.gsub(/[&<>"']/) { |c| HTML_ESC[c] }
    end
    alias h html_escape

    def url_encode(s)
      s.to_s.b.gsub(/[^a-zA-Z0-9_\-.~]/) { |m| format("%%%02X", m.ord) }
    end
    alias u url_encode

    module_function :html_escape, :h, :url_encode, :u
  end

  attr_reader :src
  attr_accessor :filename, :lineno

  def self.version
    VERSION
  end

  def initialize(str, safe_level = nil, legacy_trim = nil, legacy_eoutvar = nil, trim_mode: nil, eoutvar: "_erbout")
    trim_mode = legacy_trim if trim_mode.nil? && legacy_trim.is_a?(String)
    @trim = trim_mode.to_s
    @eoutvar = eoutvar
    @src = compile(str)
    @filename = nil
    @lineno = 0
  end

  def compile(str)
    out = +"#{@eoutvar} = +''; "
    pct = @trim.include?("%")
    dash = @trim.include?("-")
    angle = @trim.include?("<>")
    gt = @trim.include?(">") && !angle
    text = str
    if pct
      lines = text.lines.map do |l|
        if l.start_with?("%%")
          l[1..-1]
        elsif l.start_with?("%")
          "<% #{l[1..-1].chomp} %>" + (l.end_with?("\n") ? "\n" : "")
        else
          l
        end
      end
      text = lines.join
      # a line that is all code takes its newline with it
      text = text.gsub(/^<% (.*?) %>\n/) { "<%#{$1}-%>\n" }
      dash = true
    end
    pos = 0
    re = /<%(%|=|#|-)?(.*?)(-)?%>/m
    buf = +""
    emit = lambda do |s|
      next if s.empty?
      out << "#{@eoutvar} << #{s.dump}; "
    end
    while (m = re.match(text, pos))
      pre = text[pos...m.begin(0)]
      kind = m[1]
      code = m[2]
      close_dash = m[3]
      if kind == "%"
        emit.call(pre + "<%" + code + (close_dash || "") + "%>")
        pos = m.end(0)
        next
      end
      if dash && kind == "-"
        pre = pre.sub(/[ \t]*\z/, "") if pre =~ /(\A|\n)[ \t]*\z/
      end
      emit.call(pre)
      pos = m.end(0)
      case kind
      when "="
        out << "#{@eoutvar} << ((#{code}).to_s); "
      when "#"
        # comment
      else
        out << code << "\n"
      end
      if (dash && close_dash) || (angle && pre_line_start?(text, m) && text[pos] == "\n") || (gt && text[pos] == "\n")
        pos += 1 if text[pos] == "\n"
      end
    end
    emit.call(text[pos..-1].to_s)
    out << "#{@eoutvar}"
    out
  end
  private :compile

  def pre_line_start?(text, m)
    i = m.begin(0)
    i == 0 || text[i - 1] == "\n"
  end
  private :pre_line_start?

  def result(b = TOPLEVEL_BINDING)
    eval(@src, b, @filename || "(erb)", @lineno + 1)
  end

  def result_with_hash(hash)
    b = Object.new.instance_eval { binding }
    hash.each { |k, v| b.local_variable_set(k, v) }
    result(b)
  end

  def run(b = TOPLEVEL_BINDING)
    print result(b)
  end
end
