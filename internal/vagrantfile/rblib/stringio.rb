class StringIO
  include Enumerable
  attr_accessor :string, :lineno

  def self.open(*args)
    io = new(*args)
    return io unless block_given?
    begin
      yield io
    ensure
      io.close unless io.closed?
    end
  end

  def initialize(string = +"", mode = nil)
    @string = string
    @pos = 0
    @lineno = 0
    @closed_read = false
    @closed_write = false
    @pos = @string.bytesize if mode.is_a?(String) && mode.start_with?("a")
    @string.replace("") if mode.is_a?(String) && mode.start_with?("w")
  end

  def pos
    @pos
  end
  alias tell pos

  def pos=(n)
    @pos = n
  end

  def rewind
    @pos = 0
    @lineno = 0
    0
  end

  def seek(off, whence = 0)
    case whence
    when 0, :SET then @pos = off
    when 1, :CUR then @pos += off
    when 2, :END then @pos = @string.bytesize + off
    end
    0
  end

  def eof?
    @pos >= @string.bytesize
  end
  alias eof eof?

  def read(len = nil, buf = nil)
    raise IOError, "not opened for reading" if @closed_read
    if len.nil?
      s = @string.byteslice(@pos, @string.bytesize) || ""
      @pos = @string.bytesize
      s
    else
      return (len == 0 ? "" : nil) if eof?
      s = @string.byteslice(@pos, len)
      @pos += s.bytesize
      s
    end
  end

  def getc
    return nil if eof?
    rest = @string.byteslice(@pos, 4)
    c = rest[0]
    @pos += c.bytesize
    c
  end

  def ungetc(c)
    c = c.chr if c.is_a?(Integer)
    if @pos >= c.bytesize && @string.byteslice(@pos - c.bytesize, c.bytesize) == c
      @pos -= c.bytesize
    else
      @string = (@string.byteslice(0, @pos) || "") + c + (@string.byteslice(@pos, @string.bytesize) || "")
    end
    nil
  end

  def each_char
    return to_enum(:each_char) unless block_given?
    while (c = getc)
      yield c
    end
    self
  end

  def gets(sep = $/, limit = nil, chomp: false)
    raise IOError, "not opened for reading" if @closed_read
    return nil if eof?
    if sep.nil?
      line = read
    else
      rest = @string.byteslice(@pos, @string.bytesize)
      i = rest.index(sep)
      line = i ? rest.byteslice(0, rest.byteslice(0, rest.bytesize).index(sep).then { |ci| rest[0, ci + sep.size].bytesize }) : rest
      @pos += line.bytesize
    end
    @lineno += 1
    line = line.chomp(sep || "") if chomp
    $_ = line
    line
  end

  def readline(*args, **kw)
    gets(*args, **kw) or raise EOFError, "end of file reached"
  end

  def each_line(*args, **kw)
    return to_enum(:each_line, *args, **kw) unless block_given?
    while (l = gets(*args, **kw))
      yield l
    end
    self
  end
  alias each each_line

  def readlines(*args, **kw)
    a = []
    each_line(*args, **kw) { |l| a << l }
    a
  end

  def write(*args)
    raise IOError, "not opened for writing" if @closed_write
    n = 0
    args.each do |a|
      s = a.to_s
      if @pos >= @string.bytesize
        @string << ("\0" * (@pos - @string.bytesize)) if @pos > @string.bytesize
        @string << s
      else
        @string = (@string.byteslice(0, @pos) || "") + s + (@string.byteslice(@pos + s.bytesize, @string.bytesize) || "")
      end
      @pos += s.bytesize
      n += s.bytesize
    end
    n
  end

  def <<(s)
    write(s)
    self
  end

  def print(*args)
    args = [$_] if args.empty?
    write(*args)
    nil
  end

  def puts(*args)
    if args.empty?
      write("\n")
      return nil
    end
    args.flatten.each do |a|
      s = a.nil? ? "" : a.to_s
      write(s.end_with?("\n") ? s : s + "\n")
    end
    nil
  end

  def printf(fmt, *args)
    write(format(fmt, *args))
    nil
  end

  def putc(c)
    write(c.is_a?(Integer) ? c.chr : c.to_s[0])
    c
  end

  def truncate(n)
    @string.replace(@string.byteslice(0, n).ljust(n, "\0"))
    0
  end

  def size
    @string.bytesize
  end
  alias length size

  def close
    @closed_read = @closed_write = true
    nil
  end

  def close_read
    @closed_read = true
  end

  def close_write
    @closed_write = true
  end

  def closed?
    @closed_read && @closed_write
  end

  def closed_read?
    @closed_read
  end

  def closed_write?
    @closed_write
  end

  def flush
    self
  end

  def sync
    true
  end

  def sync=(v)
    v
  end

  def fsync
    0
  end

  def tty?
    false
  end
  alias isatty tty?

  def fileno
    nil
  end

  def binmode
    self
  end

  def set_encoding(*)
    self
  end

  def external_encoding
    Encoding::UTF_8
  end

  def reopen(str = +"", mode = nil)
    initialize(str, mode)
    self
  end
end
