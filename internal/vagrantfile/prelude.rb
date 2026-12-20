# The prelude of the built-in Ruby (mruby, see internal/mruby). It runs before
# loader.rb and gives mruby what a Vagrantfile expects of Ruby: the parts of
# Ruby's core library that mruby doesn't have, `require`, files, commands, the
# standard streams, and Ruby's own spelling of messages and numbers. What is
# larger or rare is in rblib/ and comes with `require`.
#
# Written from Ruby's documentation. When a Vagrantfile needs something that is
# not here, the program stops with a NotImplementedError (or a NameError or a
# NoMethodError for what Ruby has), after Host.missing! has told Go: Go then runs
# the Vagrantfile again with the computer's Ruby, if there is one and the
# Vagrantfile has not yet done anything that can't be repeated.

# The respond_to? of mruby, kept under another name: the code of the prelude and of the libraries
# asks with it, and the respond_to? that the Vagrantfile sees is defined at the end of the prelude
# (it tells Go when a method that Ruby has is missing).
module Kernel
  alias_method :__native_respond_to?, :respond_to?
end

# ------------------------------------------------------------------ host calls

module Host
  @env_marks = {}

  # Marks the string as what ENV[name] gave; returns it.
  def self.mark_env(str, name)
    @env_marks[str.object_id] = [str, name]
    str
  end

  # The variable that the string is the value of, when it came straight from ENV (and is the same object): nil otherwise.
  def self.env_name_of(str)
    m = str.is_a?(String) ? @env_marks[str.object_id] : nil
    m && m[0].equal?(str) ? m[1] : nil
  end

  ESC = { "\"" => "\\\"", "\\" => "\\\\", "\n" => "\\n", "\r" => "\\r", "\t" => "\\t", "\b" => "\\b", "\f" => "\\f" }

  class << self
    def jstr(s)
      s = s.to_s
      unless s.valid_encoding?
        return "{\"$bin\":\"" + s.bytes.map { |b| b < 16 ? "0" + b.to_s(16) : b.to_s(16) }.join + "\"}"
      end
      if s.index(/["\\\x00-\x1f]/)
        s = s.gsub(/["\\\x00-\x1f]/) { |c| ESC[c] || ("\\u00" + (c.ord < 16 ? "0" : "") + c.ord.to_s(16)) }
      end
      "\"" + s + "\""
    end

    # Ruby value -> JSON text (strings that are not UTF-8 become {"$bin": hex}).
    def json(v)
      case v
      when nil then "null"
      when true then "true"
      when false then "false"
      when Integer then v.to_s
      when Float then v.nan? || v.infinite? ? "null" : v.to_s
      when String then jstr(v)
      when Symbol then jstr(v.to_s)
      when Array then "[" + v.map { |x| json(x) }.join(",") + "]"
      when Hash then "{" + v.map { |k, x| jstr(k.to_s) + ":" + json(x) }.join(",") + "}"
      else jstr(v.to_s)
      end
    end

    # A call into Go. The answer is Ruby source: [true, value] or [false, class, message].
    def rpc(op, *args)
      r = eval(call(op, json(args)))
      return r[1] if r[0]
      raise_remote(r[1], r[2], args)
    end

    def raise_remote(cname, msg, args)
      klass = Object
      cname.split("::").each do |n|
        break klass = nil unless klass.__native_const_defined?(n) || klass.constants.include?(n.to_sym)
        klass = klass.const_get(n)
      end
      klass ||= (cname.start_with?("Errno::") ? SystemCallError : RuntimeError)
      if klass.is_a?(Class) && klass <= SystemCallError && klass != SystemCallError && klass.__native_const_defined?(:Errno) == false && false
        klass = SystemCallError
      end
      if klass.is_a?(Class) && klass <= SystemCallError
        detail = msg.to_s.empty? ? args.find { |a| a.is_a?(String) } : msg
        raise klass, detail
      end
      raise klass, msg
    end

    # The Ruby frames below this one: [file, line, method], innermost first, with
    # the frames of the prelude removed.
    def user_locs
      locs.reject { |f, _, _| f.nil? || f.start_with?("<internal:") || f.start_with?("(eval") }
    end

    # Tells Go that something that Ruby has is missing here, then raises.
    def missing!(what, err = NotImplementedError)
      rpc("note_missing", what)
      raise err, "#{what} is not available in the built-in Ruby (it is in Ruby: set WEI_RUBY=host to use the computer's Ruby)"
    end

    # Things in Ruby's syntax that mruby reads without telling: they give another result.
    def check_source(src)
      # case/when and grep on a regular expression don't set $~ for the code after them here.
      if src =~ /\$[1-9~]|\bRegexp\.last_match/ && (src =~ /\bwhen\b[^\n]*\/[^\n]*\// || src =~ /\.grep(_v)?\(/)
        missing!("$~ or $1 after case/when or grep on a regular expression (Ruby sets them, mruby does not)")
      end
      # /(?<name>...)/ =~ str assigns the local variable `name` in Ruby.
      if src =~ /\/[^\/\n]*\(\?<[A-Za-z_]\w*>[^\/\n]*\/[imxounse]*[ \t]*=~/
        missing!("a regular expression literal with named captures on the left of =~ (they become local variables in Ruby)")
      end
    end

    def cruby_has?(kind, owner, name = "")
      rpc("cruby_has", kind, owner.to_s, name.to_s)
    end

    # Whether CRuby has the method NAME for the object (one that its class or a core class above it
    # has), or, when the object is a module, a singleton method of it.
    def ruby_method?(obj, sname)
      return true if obj.class.ancestors.any? { |a| a.name && cruby_has?("i", a.name, sname) }
      obj.is_a?(Module) && (obj.singleton_class.ancestors rescue [obj]).any? { |a| a.name && cruby_has?("s", a.name, sname) }
    end

    # Whether CRuby's instances of the module have the method.
    def ruby_instance_method?(mod, sname)
      mod.ancestors.any? { |a| a.name && cruby_has?("i", a.name, sname) }
    end

    # A method that Ruby has and mruby has not was asked about (respond_to?, method_defined?,
    # method...): the answer is "no" and a Vagrantfile may take another way because of it, so Go
    # is told that another Ruby is needed.
    def note_method(obj, name)
      sname = name.to_s
      rpc("note_missing", "method #{obj.class}##{sname}") if ruby_method?(obj, sname)
    end

    def note_instance_method(mod, name)
      sname = name.to_s
      rpc("note_missing", "method #{mod}##{sname}") if ruby_instance_method?(mod, sname)
    end

    def note_constant(mod, name)
      s = name.to_s
      full = (mod == Object || s.start_with?("::")) ? s.sub(/\A::/, "") : "#{mod}::#{s}"
      rpc("note_missing", "constant #{full}") if cruby_has?("c", full)
    end
  end
end

# ------------------------------------------------------------------ constants

[:RUBY_VERSION, :RUBY_ENGINE, :RUBY_PLATFORM, :RUBY_PATCHLEVEL, :RUBY_RELEASE_DATE, :RUBY_COPYRIGHT, :RUBY_DESCRIPTION,
 :RUBY_REVISION, :RUBY_ENGINE_VERSION].each { |c| Object.send(:remove_const, c) if Object.const_defined?(c) }
RUBY_VERSION = "3.4.0"
RUBY_ENGINE = "ruby"
RUBY_ENGINE_VERSION = RUBY_VERSION
RUBY_PLATFORM = Host.rpc("platform")
RUBY_PATCHLEVEL = 0
RUBY_RELEASE_DATE = "2024-12-25"
RUBY_REVISION = "0"
RUBY_COPYRIGHT = "ruby - Copyright (C) 1993-2024 Yukihiro Matsumoto"
RUBY_DESCRIPTION = "ruby #{RUBY_VERSION} (wei built-in Ruby, mruby) [#{RUBY_PLATFORM}]"

# ------------------------------------------------------------------ exceptions

class ScriptError < Exception; end unless defined?(ScriptError)
class LoadError < ScriptError
  attr_accessor :path
end
class SecurityError < Exception; end
class SignalException < Exception; end
class Interrupt < SignalException; end
class EncodingError < StandardError; end
class ThreadError < StandardError; end
class ClosedQueueError < StopIteration; end
class NoMatchingPatternError < StandardError; end
class NoMatchingPatternKeyError < NoMatchingPatternError; end unless defined?(NoMatchingPatternKeyError)
class FiberError < StandardError; end unless defined?(FiberError)
class NotImplementedError < ScriptError; end unless defined?(NotImplementedError)

class Exception
  attr_reader :__cause

  def cause
    @__cause
  end

  def full_message(highlight: false, order: :top, **)
    bt = backtrace || []
    s = bt.empty? ? "#{self.class}: #{message}" : "#{bt[0]}: #{message} (#{self.class})"
    s += "\n" + bt[1..-1].map { |l| "\tfrom #{l}\n" }.join unless bt.size < 2
    s
  end

  def detailed_message(highlight: false, **)
    "#{message} (#{self.class})"
  end

  def backtrace_locations
    bt = backtrace
    bt && bt.map { |s| Host::Location.new(s) }
  end

  def ==(other)
    return true if equal?(other)
    other.class == self.class && other.message == message && other.backtrace == backtrace
  end
end

# mruby's own stack overflow loses its message ("stack level too deep").
class SystemStackError < Exception
  def to_s
    m = super
    m == "SystemStackError" ? "stack level too deep" : m
  end
  alias message to_s
end

# ------------------------------------------------------------------ Kernel

module Kernel
  alias __orig_raise raise

  def raise(*args, cause: (nocause = true; nil), **kw)
    args << kw unless kw.empty?
    if args.empty?
      exc = $!
      exc = RuntimeError.new("unhandled exception") if exc.nil?
    elsif args[0].is_a?(String) && args.size == 1
      exc = RuntimeError.new(args[0])
    elsif args[0].__native_respond_to?(:exception)
      exc = args.size > 1 ? args[0].exception(args[1]) : args[0].exception
      raise TypeError, "exception object expected" unless exc.is_a?(Exception)
      exc.set_backtrace(args[2]) if args.size > 2
    else
      __orig_raise TypeError, "exception class/object expected"
    end
    exc.instance_variable_set(:@__cause, cause) unless nocause
    if exc.backtrace.nil?
      exc.set_backtrace(Host.user_locs.map { |f, n, m| m ? "#{f}:#{n}:in '#{m}'" : "#{f}:#{n}:in '<main>'" })
    end
    __orig_raise exc
  end
  alias fail raise

  def warn(*msgs, uplevel: nil, category: nil)
    return nil if msgs.empty?
    msgs = msgs.flatten
    s = msgs.map { |m| m = m.to_s; m.end_with?("\n") ? m : m + "\n" }.join
    $stderr.write(s)
    nil
  end

  def abort(msg = nil)
    $stderr.puts(msg) if msg
    exit(1)
  end

  def puts(*args)
    $stdout.puts(*args)
    nil
  end

  def print(*args)
    $stdout.print(*args)
    nil
  end

  def putc(c)
    $stdout.putc(c)
    c
  end

  def printf(*args)
    return nil if args.empty?
    if args[0].is_a?(String)
      $stdout.write(format(*args))
    else
      args[0].write(format(*args[1..-1]))
    end
    nil
  end

  def p(*args)
    args.each { |a| $stdout.write(a.inspect + "\n") }
    args.size <= 1 ? args[0] : args
  end

  # pp breaks a value that doesn't fit in a line of 80 columns into lines; the built-in Ruby
  # only knows the case that does fit.
  def pp(*args)
    args.each do |a|
      Host.missing!("pp of an object with pretty_print") if a.__native_respond_to?(:pretty_print)
      s = a.inspect
      Host.missing!("pp of a value of more than one line") if s.size > 70 || s.include?("\n")
      $stdout.write(s + "\n")
    end
    args.size <= 1 ? args[0] : args
  end

  def pretty_inspect
    s = inspect
    Host.missing!("pretty_inspect of a value of more than one line") if s.size > 70 || s.include?("\n")
    s + "\n"
  end

  def display(port = $stdout)
    port.write(to_s)
    nil
  end

  def gets(*args)
    $stdin.gets(*args)
  end

  def readlines(*args)
    $stdin.readlines(*args)
  end

  def sleep(secs = nil)
    Host.missing!("sleep without a duration") if secs.nil?
    raise TypeError, "can't convert #{secs.class} into time interval" unless secs.is_a?(Numeric)
    raise ArgumentError, "time interval must not be negative" if secs < 0
    $stdout.flush
    Host.rpc("sleep", secs)
  end

  def at_exit(&blk)
    raise ArgumentError, "called without a block" unless blk
    (@@__at_exit ||= []) << blk
    blk
  end

  def __run_at_exit
    list = (@@__at_exit ||= [])
    until list.empty?
      list.pop.call
    end
  end

  def trap(*)
    "DEFAULT"
  end

  def autoload(const, path)
    Host.missing!("autoload")
  end

  def fork
    Host.missing!("fork")
  end

  # The numbers that Ruby gives for a seed (the Mersenne Twister) are not mruby's.
  def srand(seed = nil)
    Host.missing!("srand with a seed") unless seed.nil?
    0
  end

  def caller(start = 1, length = nil)
    l = Host.user_locs
    l = l.drop(start)
    l = l.first(length) if length
    l.map { |f, n, m| m ? "#{f}:#{n}:in '#{m}'" : "#{f}:#{n}:in '<main>'" }
  end

  def caller_locations(start = 1, length = nil)
    l = Host.user_locs
    l = l.drop(start)
    l = l.first(length) if length
    l.map { |f, n, m| Host::Location.new("#{f}:#{n}:in '#{m || "<main>"}'") }
  end

  def __dir__
    f = Host.user_locs.first
    return nil unless f
    File.dirname(File.realpath(f[0]))
  rescue SystemCallError
    File.dirname(File.expand_path(f[0]))
  end

  def binding_of_caller
    nil
  end
end

module Host
  class Location
    attr_reader :path, :lineno, :label

    def initialize(s)
      @s = s
      m = s.match(/\A(.*?):(\d+)(?::in [`'](.*)')?\z/)
      if m
        @path = m[1]
        @lineno = m[2].to_i
        @label = m[3]
      else
        @path = s
        @lineno = 0
      end
    end

    def absolute_path
      File.expand_path(@path)
    end

    def base_label
      @label && @label.sub(/\Ablock (\(\d+ levels\) )?in /, "")
    end

    def to_s
      @s
    end

    def inspect
      @s.inspect
    end
  end
end

# exit(true), exit(false), exit(3); SystemExit#status and #success?
class SystemExit
  def status
    @status || 0
  end

  def success?
    status == 0
  end
end

module Kernel
  def exit(status = true)
    status = 0 if status == true
    status = 1 if status == false
    e = SystemExit.new("exit")
    e.instance_variable_set(:@status, status)
    raise e
  end

  def exit!(status = true)
    exit(status)
  end
end

# $stdout and friends
$0 = "vagrant"
$PROGRAM_NAME = "vagrant"
$/ = "\n"
$, = nil
$; = nil
$VERBOSE = false
$DEBUG = false
$LOAD_PATH = []
$LOADED_FEATURES = []
$: = $LOAD_PATH
$" = $LOADED_FEATURES
$stdout.sync = true
$stderr.sync = true

# ------------------------------------------------------------------ IO

class IO
  def puts(*args)
    if args.empty?
      write("\n")
      return nil
    end
    args.each { |a| __puts_one(a, []) }
    nil
  end

  def __puts_one(a, seen)
    if a.is_a?(Array)
      return write("[...]\n") if seen.include?(a.object_id)
      a.each { |x| __puts_one(x, seen + [a.object_id]) }
    else
      s = a.nil? ? "" : a.to_s
      write(s.end_with?("\n") ? s : s + "\n")
    end
  end

  def self.binread(path, len = nil, offset = nil)
    File.open(path, "r") do |f|
      f.seek(offset) if offset
      len ? f.read(len) : f.read
    end
  end

  def self.write(path, data, *rest)
    File.write(path, data, *rest)
  end

  def self.binwrite(path, data, *rest)
    File.write(path, data, *rest)
  end

  def binmode
    self
  end

  def binmode?
    false
  end

  def fsync
    flush
    0
  end

  def fdatasync
    fsync
  end

  def external_encoding
    Encoding::UTF_8
  end

  def internal_encoding
    nil
  end

  def set_encoding(*)
    self
  end

  def to_io
    self
  end

  def winsize
    raise NotImplementedError, "winsize is not available"
  end

  def readpartial(maxlen, outbuf = nil)
    s = read(maxlen)
    raise EOFError, "end of file reached" if s.nil? || s.empty?
    s
  end

  def lineno
    @lineno || 0
  end

  attr_writer :lineno

  def each_codepoint(&blk)
    read.each_char { |c| blk.call(c.ord) }
  end
end

class File
  class << self
    def write(path, data, mode = nil, perm = nil, **kw)
      mode = kw[:mode] if kw[:mode]
      mode ||= "w"
      data = data.to_s
      File.open(path, mode) { |f| f.write(data) }
      data.bytesize
    end

    def binread(path, len = nil, offset = nil)
      IO.binread(path, len, offset).b
    end

    alias_method :__native_basename, :basename

    def basename(path, suffix = nil)
      b = __native_basename(path.__native_respond_to?(:to_path) ? path.to_path : path)
      if suffix == ".*"
        i = b.rindex(".")
        b = b[0, i] if i && i > 0
        b
      elsif suffix
        __native_basename(path, suffix)
      else
        b
      end
    end

    def readlines(path, sep = $/, limit = nil, chomp: false)
      lines = File.open(path) { |f| f.readlines }
      lines = lines.map { |l| l.chomp } if chomp
      lines
    end

    def binwrite(path, data, *rest)
      write(path, data, *rest)
    end

    def empty?(path)
      File.exist?(path) && File.size(path) == 0
    end

    def size?(path)
      File.exist?(path) && File.size(path) > 0 ? File.size(path) : nil
    end

    def stat(path)
      File::Stat.new(path, true)
    end

    def lstat(path)
      File::Stat.new(path, false)
    end

    def mtime(path)
      stat(path).mtime
    end

    def atime(path)
      stat(path).atime
    end

    def ctime(path)
      stat(path).ctime
    end

    def readable?(path)
      File.exist?(path) && Host.rpc("access", path.to_s, 4)
    end

    def writable?(path)
      File.exist?(path) && Host.rpc("access", path.to_s, 2)
    end

    def executable?(path)
      File.exist?(path) && Host.rpc("access", path.to_s, 1)
    end

    def readable_real?(path)
      readable?(path)
    end

    def writable_real?(path)
      writable?(path)
    end

    def executable_real?(path)
      executable?(path)
    end

    def world_readable?(path)
      st = (stat(path) rescue nil)
      st && (st.mode & 04) != 0 ? st.mode & 0777 : nil
    end

    def world_writable?(path)
      st = (stat(path) rescue nil)
      st && (st.mode & 02) != 0 ? st.mode & 0777 : nil
    end

    def owned?(path)
      File.exist?(path) && stat(path).uid == Process.euid
    end

    def grpowned?(path)
      File.exist?(path) && stat(path).gid == Process.egid
    end

    def setuid?(path)
      File.exist?(path) && (stat(path).mode & 04000) != 0
    end

    def setgid?(path)
      File.exist?(path) && (stat(path).mode & 02000) != 0
    end

    def sticky?(path)
      File.exist?(path) && (stat(path).mode & 01000) != 0
    end

    def pipe?(path)
      File.exist?(path) && stat(path).pipe?
    end

    def socket?(path)
      File.exist?(path) && stat(path).socket?
    end

    def blockdev?(path)
      File.exist?(path) && stat(path).blockdev?
    end

    def chardev?(path)
      File.exist?(path) && stat(path).chardev?
    end

    def ftype(path)
      lstat(path).ftype
    end

    def identical?(a, b)
      return false unless File.exist?(a) && File.exist?(b)
      sa = stat(a)
      sb = stat(b)
      sa.ino == sb.ino && sa.dev == sb.dev
    end

    def split(path)
      [dirname(path), basename(path)]
    end

    def realdirpath(path, base = nil)
      p = base ? expand_path(path, base) : expand_path(path)
      File.exist?(p) ? realpath(p) : File.join(realpath(dirname(p)), basename(p))
    end

    def chmod(mode, *paths)
      paths.each { |pa| Host.rpc("chmod", pa, mode) }
      paths.size
    end

    def utime(atime, mtime, *paths)
      at = (atime || Time.now).to_f
      mt = (mtime || Time.now).to_f
      paths.each { |pa| Host.rpc("utime", pa, at.floor, ((at - at.floor) * 1_000_000_000).to_i, mt.floor, ((mt - mt.floor) * 1_000_000_000).to_i) }
      paths.size
    end

    def chown(*)
      Host.missing!("File.chown")
    end

    def lchmod(*)
      raise NotImplementedError, "lchmod() function is unimplemented on this machine"
    end

    def link(a, b)
      Host.missing!("File.link")
    end

    def symlink(old, new)
      Host.rpc("symlink", old, new)
      0
    end

    def readlink(path)
      Host.rpc("readlink", path)
    end

    def realpath(path, base = nil)
      Host.rpc("realpath", base ? expand_path(path, base) : expand_path(path))
    end

    def truncate(path, len)
      Host.missing!("File.truncate")
    end

    def mkfifo(*)
      Host.missing!("File.mkfifo")
    end

    def fnmatch(pattern, path, flags = 0)
      Host.rpc("fnmatch", pattern, path, flags)
    end
    alias fnmatch? fnmatch

    def copy_stream(src, dst, *)
      s = src.is_a?(String) ? File.binread(src) : src.read
      if dst.is_a?(String)
        File.write(dst, s)
      else
        dst.write(s)
      end
      s.bytesize
    end
  end

  class Stat
    include Comparable
    attr_reader :size, :mode, :uid, :gid, :ino, :dev, :nlink, :blocks, :blksize

    def initialize(path, follow = true)
      a = Host.rpc("stat", path, follow ? 1 : 0)
      @size, @mode, ms, mn, as, an, cs, cn, @uid, @gid, @ino, @dev, @nlink, @blocks, @blksize = a
      @mtime = Time.at(ms, mn / 1000.0)
      @atime = Time.at(as, an / 1000.0)
      @ctime = Time.at(cs, cn / 1000.0)
    end

    attr_reader :mtime, :atime, :ctime

    def <=>(other)
      mtime <=> other.mtime
    end

    def ftype
      case @mode & 0170000
      when 0040000 then "directory"
      when 0100000 then "file"
      when 0120000 then "link"
      when 0020000 then "characterSpecial"
      when 0060000 then "blockSpecial"
      when 0010000 then "fifo"
      when 0140000 then "socket"
      else "unknown"
      end
    end

    def directory?; (@mode & 0170000) == 0040000; end
    def file?; (@mode & 0170000) == 0100000; end
    def symlink?; (@mode & 0170000) == 0120000; end
    def pipe?; (@mode & 0170000) == 0010000; end
    def socket?; (@mode & 0170000) == 0140000; end
    def chardev?; (@mode & 0170000) == 0020000; end
    def blockdev?; (@mode & 0170000) == 0060000; end
    def zero?; @size == 0; end
    def size?; @size == 0 ? nil : @size; end
    def readable?; (@mode & 0444) != 0; end
    def writable?; (@mode & 0222) != 0; end
    def executable?; (@mode & 0111) != 0; end
    def setuid?; (@mode & 04000) != 0; end
    def setgid?; (@mode & 02000) != 0; end
    def sticky?; (@mode & 01000) != 0; end
    def owned?; @uid == Process.euid; end
    def world_readable?; (@mode & 04) != 0 ? @mode & 0777 : nil; end
    def world_writable?; (@mode & 02) != 0 ? @mode & 0777 : nil; end
  end

  def path
    @path
  end
  alias to_path path

  def size
    File.size(@path)
  end

  def mtime
    File.mtime(@path)
  end

  def stat
    File.stat(@path)
  end

  def flock(*)
    0
  end

  def chmod(mode)
    File.chmod(mode, @path)
  end

  def truncate(len)
    Host.missing!("File#truncate")
  end
end

class File
  FNM_EXTGLOB = 16 unless const_defined?(:FNM_EXTGLOB)
end

class Regexp
  alias_method :__native_eqq, :===

  # === sets $~ like =~ does (grep and case/when use it).
  def ===(o)
    o = o.to_s if o.is_a?(Symbol)
    return false unless o.is_a?(String)
    !(self =~ o).nil?
  end
end

class Dir
  class << self
    def glob(pattern, flags = 0, base: nil, sort: true, &blk)
      patterns = pattern.is_a?(Array) ? pattern : [pattern]
      patterns = patterns.map { |x| x.__native_respond_to?(:to_path) ? x.to_path : x.to_str }
      res = Host.rpc("glob", patterns, base ? base.to_s : Dir.pwd, flags)
      res = res.map { |x| x }
      if blk
        res.each(&blk)
        nil
      else
        res
      end
    end

    def [](*patterns, base: nil, sort: true)
      glob(patterns, 0, base: base)
    end

    def children(path)
      entries(path) - [".", ".."]
    end

    def each_child(path, &blk)
      return children(path).each unless blk
      children(path).each(&blk)
      nil
    end

    def home(user = nil)
      return File.expand_path("~#{user}") if user
      ENV["HOME"] || Host.rpc("userinfo")[3]
    end

    def tmpdir
      ENV["TMPDIR"] || "/tmp"
    end

    def empty?(path)
      File.directory?(path) && children(path).empty?
    end

    def mktmpdir(prefix = "d", tmpdir = nil)
      Host.missing!("Dir.mktmpdir") unless defined?(::Tempfile)
    end
  end

  def children
    Dir.children(path)
  end

  def each_child(&blk)
    Dir.each_child(path, &blk)
  end
end

# ------------------------------------------------------------------ Process, Etc, commands

module Process
  CLOCK_REALTIME = 0
  CLOCK_MONOTONIC = 1
  CLOCK_PROCESS_CPUTIME_ID = 2
  CLOCK_THREAD_CPUTIME_ID = 3

  class Status
    attr_reader :pid

    def initialize(pid, exitstatus, termsig)
      @pid = pid
      @exitstatus = exitstatus
      @termsig = termsig
    end

    def exitstatus
      @exitstatus
    end

    def success?
      @exitstatus.nil? ? nil : @exitstatus == 0
    end

    def exited?
      !@exitstatus.nil?
    end

    def signaled?
      !@termsig.nil?
    end

    def termsig
      @termsig
    end

    def stopped?
      false
    end

    def to_i
      @exitstatus ? @exitstatus << 8 : (@termsig || 0)
    end

    def ==(other)
      other.is_a?(Status) ? to_i == other.to_i : to_i == other
    end

    def to_s
      @exitstatus ? "pid #{@pid} exit #{@exitstatus}" : "pid #{@pid} SIG#{@termsig}"
    end

    def inspect
      "#<Process::Status: #{to_s}>"
    end
  end

  class << self
    def pid
      @pid ||= 4000 + (Time.now.to_i % 1000)
    end

    def ppid
      1
    end

    def uid
      Host.rpc("userinfo")[1]
    end
    alias euid uid

    def gid
      Host.rpc("userinfo")[2]
    end
    alias egid gid

    def clock_gettime(id = CLOCK_REALTIME, unit = :float_second)
      t = Time.now
      case unit
      when :float_second then t.to_f
      when :float_millisecond then t.to_f * 1000
      when :float_microsecond then t.to_f * 1_000_000
      when :second then t.to_i
      when :millisecond then (t.to_f * 1000).to_i
      when :microsecond then (t.to_f * 1_000_000).to_i
      when :nanosecond then (t.to_f * 1_000_000_000).to_i
      else raise ArgumentError, "unexpected unit: #{unit}"
      end
    end

    def times
      Struct.new(:utime, :stime, :cutime, :cstime).new(0.0, 0.0, 0.0, 0.0)
    end

    def kill(*)
      Host.missing!("Process.kill")
    end

    def wait(*)
      Host.missing!("Process.wait")
    end
    alias wait2 wait
    alias waitpid wait
    alias waitall wait
    alias detach wait

    def spawn(*args)
      Host.missing!("Process.spawn")
    end

    def fork(*)
      Host.missing!("Process.fork")
    end

    def exit(*a)
      Kernel.exit(*a)
    end

    def last_status
      $?
    end

    def getpgid(*)
      pid
    end

    def setsid
      Host.missing!("Process.setsid")
    end
  end
end
$? = nil

module Signal
  def self.trap(*)
    "DEFAULT"
  end

  def self.list
    { "EXIT" => 0, "HUP" => 1, "INT" => 2, "QUIT" => 3, "KILL" => 9, "TERM" => 15 }
  end
end

module Kernel
  def __run(mode, cmd, env, opts)
    if cmd.is_a?(Array) && cmd.first.is_a?(Hash)
      env = cmd.first
      cmd = cmd[1..-1]
    end
    cmd = cmd.map { |c| c.is_a?(Array) ? c.first : c.to_s } if cmd.is_a?(Array)
    dir = opts[:chdir] || Dir.pwd
    stdin = opts[:stdin_data]
    h = nil
    if env
      h = {}
      env.each { |k, v| h[k.to_s] = v.nil? ? nil : v.to_s }
      h["$clear"] = true if opts[:unsetenv_others]
    end
    out = {}
    out["err_to_out"] = true if opts[:err] == [:child, :out] || opts[:err_to_out]
    $stdout.flush
    r = Host.rpc("run", mode, cmd, h, dir.to_s, stdin, out)
    status = r[0]
    st = Process::Status.new(r[2], status, r[1])
    $? = st
    [st, r[3], r[4]]
  end

  def system(*args, exception: false, **opts)
    env = nil
    env = args.shift if args.first.is_a?(Hash)
    cmd = args.size == 1 ? args[0].to_s : args
    begin
      st, = __run("system", cmd, env, opts)
    rescue Errno::ENOENT, Errno::EACCES
      raise if exception
      $? = Process::Status.new(0, 127, nil)
      return nil
    end
    return true if st.success?
    raise RuntimeError, "Command failed with exit #{st.exitstatus}: #{args.first}" if exception
    false
  end

  def `(cmd)
    st, out, = __run("backtick", cmd.to_s, nil, {})
    out
  end

  def exec(*args)
    env = nil
    env = args.shift if args.first.is_a?(Hash)
    cmd = args.size == 1 ? args[0].to_s : args
    st, = __run("system", cmd, env, {})
    exit(st.exitstatus || 1)
  end

  def spawn(*)
    Host.missing!("Kernel#spawn")
  end

  def open(path, *args, &blk)
    if path.to_s.start_with?("|")
      Host.missing!("Kernel#open with a command")
    end
    File.open(path, *args, &blk)
  end

  def select(*)
    Host.missing!("Kernel#select")
  end
end

class IO
  def self.popen(cmd, mode = "r", **opts, &blk)
    cmd = cmd.first if cmd.is_a?(Array) && cmd.first.is_a?(Hash) && false
    st, out, = Kernel.__run("backtick", cmd, nil, opts)
    io = StringIO.new(out)
    return blk.call(io) if blk
    io
  end
end

# ------------------------------------------------------------------ require and load

module Kernel
  def __feature_file(name)
    ext = File.extname(name)
    cands = ext == ".rb" ? [name] : (ext == ".so" || ext == ".o" ? [] : [name + ".rb"])
    cands.find { |c| File.file?(c) }
  end

  def __load_file(path, wrap = false)
    src = File.read(path)
    Host.check_source(src)
    Host.run(src, path, 1)
    true
  end

  def __try_user_file(name, base)
    if name.start_with?("/")
      f = __feature_file(name)
    elsif name.start_with?("./", "../") || name == "." || name == ".."
      f = __feature_file(File.expand_path(name, base || Dir.pwd))
    elsif name.start_with?("~")
      f = __feature_file(File.expand_path(name))
    else
      f = nil
      $LOAD_PATH.each do |d|
        f = __feature_file(File.expand_path(name, d.to_s))
        break if f
      end
    end
    f
  end

  def require(name)
    name = name.to_path if name.__native_respond_to?(:to_path)
    raise TypeError, "no implicit conversion of #{name.class} into String" unless name.is_a?(String)
    __require(name, nil)
  end

  def require_relative(name)
    name = name.to_path if name.__native_respond_to?(:to_path)
    f = Host.user_locs.first
    base = f ? File.dirname(File.realpath(f[0])) : Dir.pwd
    __require(File.expand_path(name, base), base)
  end

  def __require(name, base)
    f = __try_user_file(name, base)
    if f
      f = File.expand_path(f)
      return false if $LOADED_FEATURES.include?(f)
      $LOADED_FEATURES << f
      begin
        __load_file(f)
      rescue Exception
        $LOADED_FEATURES.delete(f)
        raise
      end
      return true
    end
    return false if $LOADED_FEATURES.include?(name)
    ext = File.extname(name)
    if ext == ".so" || ext == ".o"
      name = name[0...-ext.size]
    end
    r = Host.rpc("lib", name)
    case r[0]
    when "ok"
      return false if $LOADED_FEATURES.include?(name)
      $LOADED_FEATURES << name
      true
    when "src"
      $LOADED_FEATURES << name
      begin
        Host.run(r[1], "<internal:#{r[2]}>", 1)
      rescue Exception
        $LOADED_FEATURES.delete(name)
        raise
      end
      true
    when "missing"
      Host.rpc("note_missing", "library #{name}")
      e = LoadError.new("cannot load such file -- #{name} (the library is not in the built-in Ruby; set WEI_RUBY=host to use the computer's Ruby)")
      e.path = name
      raise e
    else
      e = LoadError.new("cannot load such file -- #{name}")
      e.path = name
      raise e
    end
  end

  def load(path, wrap = false)
    path = path.to_path if path.__native_respond_to?(:to_path)
    f = nil
    if File.file?(path)
      f = path
    elsif !path.start_with?("/")
      $LOAD_PATH.each do |d|
        c = File.expand_path(path, d.to_s)
        if File.file?(c)
          f = c
          break
        end
      end
    end
    unless f
      e = LoadError.new("cannot load such file -- #{path}")
      e.path = path
      raise e
    end
    __load_file(f, wrap)
  end

  def gem(*)
    Host.missing!("Kernel#gem")
  end
end

module Gem
  class Version
    include Comparable
    attr_reader :version

    def self.correct?(v)
      !!(v.to_s =~ /\A\s*[0-9]+(\.[0-9a-zA-Z]+)*(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?\s*\z/)
    end

    def self.create(v)
      v.is_a?(Version) ? v : new(v)
    end

    def initialize(v)
      raise ArgumentError, "Malformed version number string #{v}" unless self.class.correct?(v)
      @version = v.to_s.strip.gsub("-", ".pre.")
    end

    def segments
      @version.scan(/[0-9]+|[a-z]+/i).map { |s| s =~ /\A\d+\z/ ? s.to_i : s }
    end

    def prerelease?
      @version =~ /[a-zA-Z]/ ? true : false
    end

    def release
      return self unless prerelease?
      self.class.new(segments.take_while { |s| s.is_a?(Integer) }.join("."))
    end

    def bump
      s = segments.take_while { |x| x.is_a?(Integer) }
      s.pop if s.size > 1
      s[-1] += 1
      self.class.new(s.join("."))
    end

    def <=>(other)
      other = Version.new(other) if other.is_a?(String)
      return nil unless other.is_a?(Version)
      a = segments
      b = other.segments
      n = [a.size, b.size].max
      n.times do |i|
        x = a[i] || 0
        y = b[i] || 0
        next if x == y
        if x.is_a?(String) && y.is_a?(Integer)
          return -1
        elsif x.is_a?(Integer) && y.is_a?(String)
          return 1
        end
        return x <=> y
      end
      0
    end

    def eql?(o)
      o.is_a?(Version) && (self <=> o) == 0
    end

    def hash
      segments.hash
    end

    def to_s
      @version
    end

    def inspect
      "Gem::Version.new(#{@version.inspect})"
    end

    def approximate_recommendation
      s = segments.take_while { |x| x.is_a?(Integer) }
      s = s.first(2)
      "~> #{s.join(".")}"
    end
  end

  class Requirement
    OPS = {
      "=" => ->(v, r) { v == r },
      "!=" => ->(v, r) { v != r },
      ">" => ->(v, r) { v > r },
      "<" => ->(v, r) { v < r },
      ">=" => ->(v, r) { v >= r },
      "<=" => ->(v, r) { v <= r },
      "~>" => ->(v, r) { v >= r && v.release < r.bump },
    }

    attr_reader :requirements

    def self.create(*r)
      new(*r)
    end

    def self.default
      new(">= 0")
    end

    def self.parse(s)
      m = s.to_s.strip.match(/\A(=|!=|>=|<=|>|<|~>)?\s*([0-9]+(?:\.[0-9a-zA-Z]+)*(?:-[0-9A-Za-z.-]+)?)\z/)
      raise ArgumentError, "Illformed requirement [#{s.inspect}]" unless m
      [m[1] || "=", Version.new(m[2])]
    end

    def initialize(*reqs)
      reqs = reqs.flatten.compact
      reqs = [">= 0"] if reqs.empty?
      @requirements = reqs.map { |r| r.is_a?(Version) ? ["=", r] : self.class.parse(r) }
    end

    def satisfied_by?(v)
      v = Version.new(v) if v.is_a?(String)
      @requirements.all? { |op, r| OPS[op].call(v, r) }
    end
    alias === satisfied_by?
    alias =~ satisfied_by?

    def to_s
      @requirements.map { |op, v| "#{op} #{v}" }.join(", ")
    end
  end

  class Dependency; end
  class LoadError < ::LoadError; end
  class MissingSpecError < LoadError; end

  def self.win_platform?
    false
  end

  def self.ruby_version
    Version.new(RUBY_VERSION)
  end

  def self.path
    []
  end

  def self.default_dir
    ""
  end

  def self.loaded_specs
    {}
  end

  def self.ruby
    "/usr/bin/ruby"
  end
  VERSION = "3.6.2"
end

module RbConfig
  CONFIG = {
    "host_os" => "linux", "host_cpu" => RUBY_PLATFORM.split("-").first, "arch" => RUBY_PLATFORM, "target_os" => "linux",
    "ruby_version" => "3.4.0", "MAJOR" => "3", "MINOR" => "4", "TEENY" => "0", "PATCHLEVEL" => "0", "ruby_install_name" => "ruby",
    "RUBY_INSTALL_NAME" => "ruby", "EXEEXT" => "", "bindir" => "/usr/bin", "prefix" => "/usr", "host" => RUBY_PLATFORM,
    "build_os" => "linux", "DLEXT" => "so", "RUBY_PROGRAM_VERSION" => "3.4.0", "target_cpu" => RUBY_PLATFORM.split("-").first,
  }

  def self.ruby
    "/usr/bin/ruby"
  end
end

TOPLEVEL_BINDING = binding

# ------------------------------------------------------------------ Etc and friends are in rblib/

# ------------------------------------------------------------------ messages and numbers as Ruby spells them

# Float#round and the digits of "%f", as CRuby does them (they differ from C's in the last digit
# of values like 0.15).
class Float
  alias_method :__native_round, :round

  def self.__half_mode(half)
    return :up if half.nil?
    m = half.to_s
    return m.to_sym if m == "up" || m == "even" || m == "down"
    raise ArgumentError, "invalid rounding mode: #{m}"
  end

  def self.__round_to(x, s, mode)
    xs = x * s
    case mode
    when :up
      f = xs.__native_round.to_f
      return f if s == 1.0
      if x > 0
        f += 1 if ((f + 0.5) / s) <= x
      else
        f -= 1 if ((f - 0.5) / s) >= x
      end
      f
    when :down
      f = xs.__native_round.to_f
      if x > 0
        f -= 1 if ((f - 0.5) / s) >= x
      else
        f += 1 if ((f + 0.5) / s) <= x
      end
      f
    else
      if x > 0.0
        f = xs.floor.to_f
        d = xs - f
        if d > 0.5
          d = 1.0
        elsif d == 0.5 || ((f + 0.5) / s) <= x
          d = f % 2.0
        else
          d = 0.0
        end
        f + d
      elsif x < 0.0
        f = xs.ceil.to_f
        d = f - xs
        if d > 0.5
          d = 1.0
        elsif d == 0.5 || ((f - 0.5) / s) >= x
          d = (-f) % 2.0
        else
          d = 0.0
        end
        f - d
      else
        x
      end
    end
  end

  def round(nd = 0, half: nil)
    mode = Float.__half_mode(half)
    raise TypeError, "no implicit conversion from nil to integer" if nd.nil?
    nd = nd.to_i
    return __native_round(nd) if nd < 0 && mode == :up
    if nd < 0
      return to_i.round(nd, half: half)
    end
    if nd == 0
      raise FloatDomainError, to_s if nan? || infinite?
      return __native_round if mode == :up
      return Float.__round_to(self, 1.0, mode).to_i
    end
    return self if nan? || infinite? || self == 0.0
    binexp = Math.frexp(self)[1]
    return self if nd >= (Float::DIG + 2) - (binexp > 0 ? binexp / 4 : binexp / 3 - 1)
    return 0.0 if self > 0.0 && nd < -(binexp > 0 ? binexp / 3 + 1 : binexp / 4)
    Host.missing!("Float#round with more than 14 digits") if nd > 14
    f = 10.0**nd
    Float.__round_to(self, f, mode) / f
  end

  # The first 15 significant digits: [digits, point] (0.15 is ["15", 0]). CRuby's printf rounds
  # these, not the exact value of the double.
  def __digits15
    m = Kernel.__native_format_one("%.14e", abs).match(/\A(\d)\.(\d+)e([+-]\d+)\z/)
    digits = m[1] + m[2]
    [digits.sub(/0+\z/, ""), m[3].to_i + 1]
  end

  # printf of CRuby rounds the first 15 digits of a value, to even when they are a tie ("0.15" at
  # one digit), where C rounds the exact value of the double. This is the Float to give to C's
  # printf instead: the value rounded that way, or self.
  def __printf_value(conv, prec)
    return self if nan? || infinite? || self == 0.0
    digits, point = __digits15
    keep = case conv
           when "f" then point + prec
           when "e", "E" then prec + 1
           else prec == 0 ? 1 : prec
           end
    return self if keep < 1 || digits.size != keep + 1 || digits[-1] != "5"
    head = digits[0, keep]
    n = head.to_i + (head[-1].to_i.odd? ? 1 : 0)
    v = Float("#{n}e#{point - keep}")
    self < 0 ? -v : v
  end
end

class Integer
  alias_method :__native_round, :round
  alias_method :__native_pow, :**

  def round(nd = 0, half: nil)
    mode = Float.__half_mode(half)
    return __native_round(nd) if nd >= 0 || mode == :up && half.nil?
    unit = 10**(-nd)
    q, r = abs.divmod(unit)
    twice = r * 2
    up = if twice > unit then true
         elsif twice < unit then false
         else
           mode == :up || (mode == :even && q.odd?)
         end
    v = (q + (up ? 1 : 0)) * unit
    self < 0 ? -v : v
  end

  def **(other)
    if other.is_a?(Integer) && other < 0
      raise ZeroDivisionError, "divided by 0" if self == 0
      return Rational(1, __native_pow(-other)) if self > 0 || true
    end
    __native_pow(other)
  end

  def [](i)
    (self >> i) & 1
  end
end

# Methods that take options that mruby's don't.
class Integer
  def pred
    self - 1
  end

  def ord
    self
  end

  def gcdlcm(o)
    [gcd(o), lcm(o)]
  end

  def numerator
    self
  end

  def denominator
    1
  end

  def real?
    true
  end

  def abs2
    self * self
  end

  def coerce(o)
    o.is_a?(Float) ? [o, to_f] : [Integer(o), self]
  end
end

class Numeric
  def step(limit = nil, step = 1, by: nil, to: nil, &blk)
    limit = to if to
    step = by if by
    raise ArgumentError, "step can't be 0" if step == 0
    return to_enum(:step, limit, step) unless blk
    if self.is_a?(Float) || limit.is_a?(Float) || step.is_a?(Float)
      n = limit ? ((limit - self) / step.to_f + 1e-9).floor : nil
      i = 0
      while n.nil? || i <= n
        blk.call(self + i * step)
        i += 1
      end
    else
      x = self
      while limit.nil? || (step > 0 ? x <= limit : x >= limit)
        blk.call(x)
        x += step
      end
    end
    self
  end
end

class Range
  def step(n = 1, &blk)
    return to_enum(:step, n) unless blk
    raise ArgumentError, "step can't be 0" if n == 0
    raise ArgumentError, "step can't be negative" if n < 0 && false
    if self.begin.is_a?(Numeric)
      x = self.begin
      if x.is_a?(Float) || n.is_a?(Float) || self.end.is_a?(Float)
        cnt = self.end.nil? ? nil : ((self.end - x) / n.to_f + 1e-9).floor
        i = 0
        while cnt.nil? || i <= cnt
          v = x + i * n
          break if exclude_end? && !self.end.nil? && v >= self.end
          blk.call(v)
          i += 1
        end
      else
        while self.end.nil? || (exclude_end? ? x < self.end : x <= self.end)
          blk.call(x)
          x += n
        end
      end
    else
      i = 0
      each do |v|
        blk.call(v) if i % n == 0
        i += 1
      end
    end
    self
  end
  alias % step

  def bsearch(&blk)
    lo = self.begin
    hi = exclude_end? ? self.end - 1 : self.end
    found = nil
    while lo <= hi
      mid = (lo + hi) / 2
      r = blk.call(mid)
      if r == true || r == 0
        found = mid
        break if r == 0
        hi = mid - 1
      elsif r == false || r.nil? || (r.is_a?(Numeric) && r > 0)
        lo = mid + 1
      else
        hi = mid - 1
      end
    end
    found
  end
end

module Enumerable
  def slice_when(&blk)
    res = []
    cur = nil
    prev = nil
    first = true
    each do |x|
      if first
        cur = [x]
        first = false
      elsif blk.call(prev, x)
        res << cur
        cur = [x]
      else
        cur << x
      end
      prev = x
    end
    res << cur if cur
    res.each
  end

  def chunk_while(&blk)
    slice_when { |a, b| !blk.call(a, b) }
  end

  def slice_before(pat = nil, &blk)
    res = []
    each do |x|
      hit = blk ? blk.call(x) : (pat === x)
      if res.empty? || hit
        res << [x]
      else
        res.last << x
      end
    end
    res.each
  end

  def slice_after(pat = nil, &blk)
    res = []
    open = false
    each do |x|
      if open
        res.last << x
      else
        res << [x]
      end
      open = !(blk ? blk.call(x) : (pat === x))
    end
    res.each
  end

  def compact
    to_a.compact
  end

  def to_set(&blk)
    Set.new(self, &blk)
  end
end

class Array
  def to_set(&blk)
    Set.new(self, &blk)
  end

  def shelljoin
    require "shellwords"
    Shellwords.join(self)
  end
end

module Enumerable
  alias_method :__native_min, :min if method_defined?(:min)
  alias_method :__native_max, :max if method_defined?(:max)

  # Ruby's sum: Integers exactly, then Kahan-Babuska summation for the Floats.
  def sum(init = 0, &blk)
    ary = blk ? map(&blk) : to_a
    v = init
    n = ary.size
    i = 0
    while i < n && v.is_a?(Integer) && ary[i].is_a?(Integer)
      v += ary[i]
      i += 1
    end
    if i < n && (v.is_a?(Float) || v.is_a?(Integer)) && ary[i].is_a?(Float) && !v.is_a?(Float) || (v.is_a?(Float) && i < n && (ary[i].is_a?(Float) || ary[i].is_a?(Integer)))
      f = v.to_f
      c = 0.0
      while i < n
        e = ary[i]
        break unless e.is_a?(Float) || e.is_a?(Integer)
        x = e.to_f
        if f.nan?
        elsif x.nan?
          f = x
        elsif x.infinite?
          f = (f.infinite? && (x < 0) != (f < 0)) ? Float::NAN : x
        elsif f.infinite?
        else
          t = f + x
          if f.abs >= x.abs
            c += ((f - t) + x)
          else
            c += ((x - t) + f)
          end
          f = t
        end
        i += 1
      end
      f += c
      v = f
    end
    while i < n
      v += ary[i]
      i += 1
    end
    v
  end

  def min(n = nil, &blk)
    return (blk ? to_a.__native_min(&blk) : to_a.__native_min) if n.nil?
    (blk ? to_a.sort(&blk) : to_a.sort).first(n)
  end

  def max(n = nil, &blk)
    return (blk ? to_a.__native_max(&blk) : to_a.__native_max) if n.nil?
    (blk ? to_a.sort(&blk) : to_a.sort).reverse.first(n)
  end
end

class Array
  alias_method :__native_min, :min
  alias_method :__native_max, :max

  def sum(init = 0, &blk)
    Enumerable.instance_method(:sum).bind(self).call(init, &blk)
  end

  def min(n = nil, &blk)
    return (blk ? __native_min(&blk) : __native_min) if n.nil?
    (blk ? sort(&blk) : sort).first(n)
  end

  def max(n = nil, &blk)
    return (blk ? __native_max(&blk) : __native_max) if n.nil?
    (blk ? sort(&blk) : sort).reverse.first(n)
  end

  alias_method :__native_concat, :concat

  def concat(*others)
    others.each { |o| __native_concat(o) }
    self
  end
end

class KeyError
  attr_reader :key, :receiver

  def initialize(msg = nil, receiver: nil, key: nil)
    super(msg)
    @receiver = receiver
    @key = key
  end
end

class Exception
  def inspect
    m = to_s
    return self.class.name.to_s if m.empty?
    "#<#{self.class.name}: #{m}>"
  end
end

class Hash
  alias_method :__native_fetch, :fetch

  def fetch(key, *default, &blk)
    __native_fetch(key, *default, &blk)
  rescue KeyError => e
    raise KeyError.new(e.message, receiver: self, key: key)
  end

  alias_method :__native_transform_keys, :transform_keys

  def transform_keys(map = nil, &blk)
    return __native_transform_keys(&blk) if map.nil?
    r = {}
    each { |k, v| r[map.key?(k) ? map[k] : (blk ? blk.call(k) : k)] = v }
    r
  end
end

class Struct
  alias_method :__native_each, :each

  def each(&blk)
    return to_a.each unless blk
    __native_each(&blk)
  end
end

class Set
  def ^(enum)
    n = Set.new(enum)
    each { |o| n.add(o) unless n.delete?(o) }
    n
  end

  def inspect
    "#<Set: {#{to_a.map(&:inspect).join(", ")}}>"
  end
  alias to_s inspect

  def compare_by_identity
    Host.missing!("Set#compare_by_identity")
  end
end

class Hash
  def compare_by_identity
    Host.missing!("Hash#compare_by_identity")
  end
end

class Symbol
  alias_method :__native_inspect, :inspect

  def inspect
    n = to_s
    if n.bytesize != n.length && n =~ /\A([A-Za-z_]|[^\x00-\x7f])([A-Za-z0-9_]|[^\x00-\x7f])*[?!=]?\z/
      ":" + n
    else
      __native_inspect
    end
  end

  def start_with?(*a)
    to_s.start_with?(*a)
  end

  def end_with?(*a)
    to_s.end_with?(*a)
  end

  def succ
    to_s.succ.to_sym
  end
  alias next succ

  def swapcase
    to_s.swapcase.to_sym
  end
end

class String
  def unicode_normalize(form = :nfc)
    Host.missing!("String#unicode_normalize")
  end

  def encode(enc = nil, *rest, **opts)
    to = enc.nil? ? Encoding::UTF_8 : Encoding.find(enc)
    unless rest.empty? || (rest.size == 1 && rest[0].to_s.upcase == "UTF-8")
      Host.missing!("String#encode with a source encoding")
    end
    Host.missing!("String#encode option #{(opts.keys - [:invalid, :undef, :replace, :fallback]).first}") unless (opts.keys - [:invalid, :undef, :replace, :fallback]).empty?
    if self.encoding == Encoding::BINARY && bytes.any? { |b| b >= 0x80 } && to != Encoding::BINARY
      raise Encoding::UndefinedConversionError, "\"\\x#{format("%02X", bytes.find { |b| b >= 0x80 })}\" from ASCII-8BIT to #{to.name}" unless opts[:undef] == :replace
    end
    src = self
    unless src.valid_encoding?
      if opts[:invalid] == :replace
        src = src.scrub(opts[:replace] || (to == Encoding::UTF_8 ? "\u{FFFD}" : "?"))
      else
        bad = src.bytes.find { |b| b >= 0x80 }
        raise Encoding::InvalidByteSequenceError, "\"\\x#{format("%02X", bad)}\" on UTF-8"
      end
    end
    if to == Encoding::UTF_8
      return src.dup
    end
    name = to.name
    out = []
    repl = opts[:replace]
    src.each_char do |c|
      o = c.ord
      case name
      when "US-ASCII", "ISO-8859-1"
        lim = name == "US-ASCII" ? 0x80 : 0x100
        if o < lim
          out << o
        else
          r = nil
          fb = opts[:fallback]
          r = fb.__native_respond_to?(:call) ? fb.call(c) : fb[c] if fb
          if r
            r.encode(to).bytes.each { |b| out << b }
          elsif opts[:undef] == :replace
            (repl || "?").bytes.each { |b| out << b }
          else
            raise Encoding::UndefinedConversionError, "U+#{format("%04X", o)} from UTF-8 to #{name}"
          end
        end
      when "UTF-16LE", "UTF-16BE"
        units = o > 0xffff ? [0xd800 + ((o - 0x10000) >> 10), 0xdc00 + ((o - 0x10000) & 0x3ff)] : [o]
        units.each { |u| name == "UTF-16LE" ? (out << (u & 0xff) << (u >> 8)) : (out << (u >> 8) << (u & 0xff)) }
      when "UTF-32LE"
        out << (o & 0xff) << ((o >> 8) & 0xff) << ((o >> 16) & 0xff) << (o >> 24)
      when "UTF-32BE"
        out << (o >> 24) << ((o >> 16) & 0xff) << ((o >> 8) & 0xff) << (o & 0xff)
      when "ASCII-8BIT"
        raise Encoding::UndefinedConversionError, "U+#{format("%04X", o)} from UTF-8 to ASCII-8BIT" if o >= 0x80
        out << o
      else
        Host.missing!("String#encode to #{name}")
      end
    end
    # The result has no encoding of its own here: its bytes are right, `encoding` says binary.
    out.pack("C*")
  end

  def to_c
    Host.missing!("String#to_c")
  end

  def each_grapheme_cluster(&blk)
    each_char(&blk)
  end

  def grapheme_clusters
    chars
  end

  def dedup
    -self
  end

  def sum(bits = 16)
    bytes.inject(0) { |a, b| a + b } & ((1 << bits) - 1)
  end

  def shellescape
    require "shellwords"
    Shellwords.escape(self)
  end

  def shellsplit
    require "shellwords"
    Shellwords.split(self)
  end
end

# Encoding objects: mruby has strings for them, and its String#encoding returns
# the constants of the module Encoding, so these are replaced by objects.
module Encoding
  class Enc
    attr_reader :name

    def initialize(name, names = [])
      @name = name
      @names = [name] + names
    end

    def names
      @names
    end

    def to_s
      @name
    end

    def inspect
      @name == "ASCII-8BIT" ? "#<Encoding:BINARY (ASCII-8BIT)>" : "#<Encoding:#{@name}>"
    end

    def ascii_compatible?
      !@name.start_with?("UTF-16", "UTF-32")
    end

    def dummy?
      false
    end
  end

  remove_const(:UTF_8)
  remove_const(:ASCII_8BIT)
  remove_const(:BINARY)
  UTF_8 = Enc.new("UTF-8", ["CP65001"])
  ASCII_8BIT = Enc.new("ASCII-8BIT", ["BINARY"])
  BINARY = ASCII_8BIT
  US_ASCII = Enc.new("US-ASCII", ["ASCII", "ANSI_X3.4-1968", "646"])
  ISO_8859_1 = Enc.new("ISO-8859-1", ["ISO8859-1"])
  UTF_16LE = Enc.new("UTF-16LE")
  UTF_16BE = Enc.new("UTF-16BE")
  UTF_32LE = Enc.new("UTF-32LE")
  UTF_32BE = Enc.new("UTF-32BE")
  Shift_JIS = Enc.new("Shift_JIS")
  EUC_JP = Enc.new("EUC-JP")
  Windows_1252 = Enc.new("Windows-1252", ["CP1252"])
  ALL = [UTF_8, ASCII_8BIT, US_ASCII, ISO_8859_1, UTF_16LE, UTF_16BE, UTF_32LE, UTF_32BE, Shift_JIS, EUC_JP, Windows_1252]

  class CompatibilityError < EncodingError; end
  class UndefinedConversionError < EncodingError; end
  class InvalidByteSequenceError < EncodingError; end
  class ConverterNotFoundError < EncodingError; end

  class << self
    def find(n)
      return n if n.is_a?(Enc)
      s = n.to_s.upcase
      return UTF_8 if s == "LOCALE" || s == "EXTERNAL" || s == "FILESYSTEM"
      ALL.find { |e| e.names.any? { |x| x.upcase == s } } or begin
        # Ruby knows these names (Encoding.name_list); the built-in Ruby doesn't convert them.
        Host.missing!("encoding #{n}") if s =~ /\A(UTF-(16|32)|SHIFT_JIS|EUC-JP|WINDOWS-\d+|ISO-8859-\d+|CP\d+|GBK|BIG5|EUC-KR)\z/
        raise ArgumentError, "unknown encoding name - #{n}"
      end
    end

    def default_external
      UTF_8
    end

    def default_internal
      nil
    end

    def default_external=(*); end
    def default_internal=(*); end

    def list
      ALL
    end

    def name_list
      ALL.flat_map(&:names)
    end

    def compatible?(a, b)
      UTF_8
    end
  end
end

class String
  alias __force_encoding force_encoding

  def force_encoding(enc)
    e = Encoding.find(enc)
    if e == Encoding::UTF_8
      __force_encoding("UTF-8")
    elsif e == Encoding::ASCII_8BIT
      __force_encoding("ASCII-8BIT")
    else
      Host.missing!("String#force_encoding(#{e.name})")
    end
    self
  end

  def b
    dup.force_encoding("ASCII-8BIT")
  end

  # Invalid bytes become U+FFFD, a run of bytes that begins a character counts once.
  def scrub(repl = nil, &blk)
    return dup if valid_encoding?
    out = +""
    bs = bytes
    i = 0
    n = bs.size
    while i < n
      b = bs[i]
      len = b < 0x80 ? 1 : (b >= 0xC2 && b <= 0xDF ? 2 : (b >= 0xE0 && b <= 0xEF ? 3 : (b >= 0xF0 && b <= 0xF4 ? 4 : 0)))
      ok = false
      if len > 0 && i + len <= n
        ok = true
        (1...len).each do |k|
          c = bs[i + k]
          lo = 0x80
          hi = 0xBF
          if k == 1
            lo = 0xA0 if b == 0xE0
            hi = 0x9F if b == 0xED
            lo = 0x90 if b == 0xF0
            hi = 0x8F if b == 0xF4
          end
          ok = false unless c >= lo && c <= hi
        end
      end
      if ok
        out << bs[i, len].pack("C*").force_encoding("UTF-8")
        i += len
      else
        j = i + 1
        if len > 1
          (1...len).each do |k|
            break unless i + k < n
            c = bs[i + k]
            lo = 0x80
            hi = 0xBF
            if k == 1
              lo = 0xA0 if b == 0xE0
              hi = 0x9F if b == 0xED
              lo = 0x90 if b == 0xF0
              hi = 0x8F if b == 0xF4
            end
            break unless c >= lo && c <= hi
            j = i + k + 1
          end
        end
        bad = bs[i...j].pack("C*")
        out << (blk ? blk.call(bad) : (repl || "�"))
        i = j
      end
    end
    out
  end

  def scrub!(repl = nil, &blk)
    replace(scrub(repl, &blk))
  end

  def unicode_normalized?(*)
    true
  end
end

# ------------------------------------------------------------------ Time

# mruby's Time keeps microseconds, and its strftime and its zones are not Ruby's. This one counts
# nanoseconds since the epoch in an Integer, as CRuby does (without CRuby's exact fractions: a
# Float that has more digits than nanoseconds makes inspect, subsec and to_r call missing!).
module Host
  NATIVE_TIME = ::Time
end
Object.send(:remove_const, :Time)

class Time
  include Comparable

  MONTHNAMES = %w[January February March April May June July August September October November December].freeze
  DAYNAMES = %w[Sunday Monday Tuesday Wednesday Thursday Friday Saturday].freeze
  NS = 1_000_000_000

  class << self
    # days since 1970-01-01 -> [year, month, day]
    def __civil(days)
      z = days + 719468
      era = z / 146097
      doe = z - era * 146097
      yoe = (doe - doe / 1460 + doe / 36524 - doe / 146096) / 365
      y = yoe + era * 400
      doy = doe - (365 * yoe + yoe / 4 - yoe / 100)
      mp = (5 * doy + 2) / 153
      d = doy - (153 * mp + 2) / 5 + 1
      m = mp < 10 ? mp + 3 : mp - 9
      [m <= 2 ? y + 1 : y, m, d]
    end

    def __days(y, m, d)
      y -= 1 if m <= 2
      era = y / 400
      yoe = y - era * 400
      doy = (153 * (m > 2 ? m - 3 : m + 9) + 2) / 5 + d - 1
      doe = yoe * 365 + yoe / 4 - yoe / 100 + doy
      era * 146097 + doe - 719468
    end

    def __leap?(y)
      (y % 4 == 0 && y % 100 != 0) || y % 400 == 0
    end

    # Seconds as a number (Integer, Float, Rational) -> nanoseconds (floor), and whether the
    # number had a part below a nanosecond.
    def __to_ns(x, what = "an exact number")
      case x
      when Integer then [x * NS, false]
      when Float
        raise FloatDomainError, x.to_s unless x.finite?
        return [0, false] if x == 0
        m, e = Math.frexp(x.abs)
        mant = (m * 9007199254740992).to_i
        sh = e - 53
        num = mant * NS
        if sh >= 0
          total = num << sh
          rem = false
        else
          total = num >> -sh
          rem = (num & ((1 << -sh) - 1)) != 0
        end
        total = x < 0 ? -total - (rem ? 1 : 0) : total
        [total, rem]
      else
        if defined?(::Rational) && x.is_a?(::Rational)
          n = x.numerator * NS
          [n.div(x.denominator), n % x.denominator != 0]
        elsif x.__native_respond_to?(:to_r) && !x.is_a?(String) && !x.nil?
          Host.missing!("Time with #{x.class} seconds")
        else
          raise TypeError, "can't convert #{x.class} into an exact number"
        end
      end
    end

    def __tz(sec)
      Host.rpc("tz", ENV["TZ"], sec)
    end

    def __new(ns, mode, off = nil, zone = nil, exact = false)
      t = allocate
      t.__init(ns, mode, off, zone, exact)
      t
    end

    # Time.now, Time.at(...) in a zone (nil: local)
    def __in_zone(ns, zone, exact = false)
      return __new(ns, :local, nil, nil, exact) if zone.nil?
      mode, off = __parse_zone(zone)
      __new(ns, mode, off, nil, exact)
    end

    # "+09:00", "-0500", "UTC", "Z", Integer -> [:utc, 0] or [:fixed, seconds]
    def __parse_zone(z)
      case z
      when Integer
        raise ArgumentError, "utc_offset out of range" if z <= -86400 || z >= 86400
        [:fixed, z]
      when String
        return [:utc, 0] if z == "UTC" || z == "Z"
        if (m = /\A([-+])(\d\d)(?::?(\d\d)(?::?(\d\d))?)?\z/.match(z))
          h, mi, s = m[2].to_i, m[3].to_i, m[4].to_i
          raise ArgumentError, "utc_offset out of range" if h > 23 || mi > 59 || s > 59
          [:fixed, (m[1] == "-" ? -1 : 1) * (h * 3600 + mi * 60 + s)]
        elsif z =~ /\A[A-IK-Z]\z/
          c = z.ord
          h = c <= 73 ? c - 64 : (c <= 77 ? c - 65 : (c <= 89 ? -(c - 77) : 0))
          [:fixed, h * 3600]
        else
          raise ArgumentError, "\"+HH:MM\", \"-HH:MM\", \"UTC\" or \"A\"..\"I\",\"K\"..\"Z\" expected for utc_offset: #{z}"
        end
      when nil then [:local, nil]
      else
        if z.__native_respond_to?(:utc_to_local) || z.__native_respond_to?(:local_to_utc)
          Host.missing!("Time with a timezone object")
        end
        raise TypeError, "can't convert #{z.class} into an exact number" unless z.__native_respond_to?(:to_int)
        __parse_zone(z.to_int)
      end
    end

    def now(**o)
      zone = o[:in]
      n = Host::NATIVE_TIME.now
      __in_zone(n.to_i * NS + n.usec * 1000, zone)
    end

    def at(sec, sub = nil, unit = :microsecond, **o)
      zone = o[:in]
      if sec.is_a?(Time)
        raise ArgumentError, "wrong number of arguments (given 2, expected 1)" if sub
        return zone ? sec.getlocal(zone) : sec.dup
      end
      ns, ex = __to_ns(sec)
      if sub
        mult = case unit
               when :millisecond then 1_000_000
               when :usec, :microsecond then 1_000
               when :nsec, :nanosecond then 1
               else raise ArgumentError, "unexpected unit: #{unit}"
               end
        sn, sex = __to_ns(sub)
        ns += sn * mult / NS
        ex ||= sex
      end
      __in_zone(ns, zone, ex)
    end

    # month: Integer, "jan".."dec", "1".."12"
    def __month(m)
      return 1 if m.nil?
      if m.is_a?(String)
        i = %w[jan feb mar apr may jun jul aug sep oct nov dec].index(m.downcase)
        return i + 1 if i
        m = Integer(m, 10)
      end
      m = m.to_int unless m.is_a?(Integer)
      raise ArgumentError, "mon out of range" if m < 1 || m > 12
      m
    end

    def __int(x, default = 0)
      return default if x.nil?
      return x if x.is_a?(Integer)
      return Integer(x, 10) if x.is_a?(String)
      x.to_int
    end

    # [ns since the epoch as if the civil time were UTC, exact]
    def __civil_ns(y, mo, d, h, mi, s, us)
      y = y.is_a?(String) ? Integer(y, 10) : (y.is_a?(Integer) ? y : y.to_int)
      mo = __month(mo)
      d = __int(d, 1)
      raise ArgumentError, "argument out of range" if d < 1 || d > 31
      h = __int(h)
      raise ArgumentError, "hour out of range" if h < 0 || h > 24
      mi = __int(mi)
      raise ArgumentError, "min out of range" if mi < 0 || mi > 59
      sns, ex = s.nil? ? [0, false] : (s.is_a?(String) ? [Integer(s, 10) * NS, false] : __to_ns(s))
      raise ArgumentError, "sec out of range" if sns < 0 || sns >= 61 * NS
      raise ArgumentError, "argument out of range" if h == 24 && (mi != 0 || sns != 0)
      if us
        uns, uex = __to_ns(us)
        sns += uns / 1_000_000
        ex ||= uex
      end
      days = __days(y, mo, 1) + d - 1
      [(days * 86400 + h * 3600 + mi * 60) * NS + sns, ex]
    end

    def utc(y, mo = nil, d = nil, h = nil, mi = nil, s = nil, us = nil)
        ns, ex = __civil_ns(y, mo, d, h, mi, s, us)
      __new(ns, :utc, 0, "UTC", ex)
    end
    alias gm utc

    def local(y, mo = nil, d = nil, h = nil, mi = nil, s = nil, us = nil)
      ns, ex = __civil_ns(y, mo, d, h, mi, s, us)
      __new(__local_to_utc(ns), :local, nil, nil, ex)
    end
    alias mktime local

    # nanoseconds of a civil time in the local zone -> nanoseconds since the epoch
    def __local_to_utc(civil_ns)
      sec = civil_ns.div(NS)
      frac = civil_ns % NS
      Host.rpc("mktime", ENV["TZ"], sec) * NS + frac
    end

    def new(y = nil, mo = nil, d = nil, h = nil, mi = nil, s = nil, zone = nil, **o)
      inz = o[:in]
      return now(in: inz || zone) if y.nil?
      if y.is_a?(String) && mo.nil?
        return __from_string(y, inz)
      end
      zone = inz if zone.nil?
      ns, ex = __civil_ns(y, mo, d, h, mi, s, nil)
      if zone.nil?
        __new(__local_to_utc(ns), :local, nil, nil, ex)
      else
        mode, off = __parse_zone(zone)
        __new(ns - off * NS, mode, off, mode == :utc ? "UTC" : nil, ex)
      end
    end

    def __from_string(str, zone)
      m = /\A\s*(\d{4,})-(\d\d)-(\d\d)(?:[ T](\d\d):(\d\d):(\d\d)(?:\.(\d+))?)?\s*(Z|UTC|[-+]\d\d(?::?\d\d(?::?\d\d)?)?)?\s*\z/.match(str)
      raise ArgumentError, "can't parse: #{str.inspect}" unless m
      frac = m[7] ? (m[7] + "000000000")[0, 9].to_i : 0
      ns, = __civil_ns(m[1].to_i, m[2].to_i, m[3].to_i, m[4].to_i, m[5].to_i, m[6].to_i, nil)
      ns += frac
      z = m[8] || zone
      if z.nil?
        __new(__local_to_utc(ns), :local)
      else
        mode, off = __parse_zone(z)
        __new(ns - off * NS, mode, off, mode == :utc ? "UTC" : nil)
      end
    end
  end

  def __init(ns, mode, off, zone, exact)
    @ns = ns
    @mode = mode
    @exact = exact
    case mode
    when :utc
      @off = 0
      @zone = "UTC"
      @dst = false
    when :fixed
      @off = off
      @zone = nil
      @dst = false
    else
      o, z, d = Time.__tz(ns.div(NS))
      @off = o
      @zone = z
      @dst = d
    end
    @f = nil
  end

  def initialize_copy(o)
    super
  end

  # [year, month, day, hour, min, sec, wday, yday]
  def __fields
    @f ||= begin
      s = @ns.div(NS) + @off
      days = s.div(86400)
      r = s - days * 86400
      y, mo, d = Time.__civil(days)
      yday = days - Time.__days(y, 1, 1) + 1
      [y, mo, d, r / 3600, r % 3600 / 60, r % 60, (days + 4) % 7, yday]
    end
  end

  def year; __fields[0]; end
  def month; __fields[1]; end
  alias mon month
  def day; __fields[2]; end
  alias mday day
  def hour; __fields[3]; end
  def min; __fields[4]; end
  def sec; __fields[5]; end
  def wday; __fields[6]; end
  def yday; __fields[7]; end
  def nsec; @ns % NS; end
  alias tv_nsec nsec
  def usec; nsec / 1000; end
  alias tv_usec usec
  def to_i; @ns.div(NS); end
  alias tv_sec to_i
  def to_f; to_i + (@ns % NS) / 1e9; end
  def utc_offset; @off; end
  alias gmt_offset utc_offset
  alias gmtoff utc_offset
  def zone; @zone; end
  def utc?; @mode == :utc; end
  alias gmt? utc?
  def dst?; @dst; end
  alias isdst dst?

  def subsec
    __exact!
    n = @ns % NS
    n == 0 ? 0 : Rational(n, NS)
  end

  def to_r
    __exact!
    Rational(@ns, NS)
  end

  def __exact!
    Host.missing!("Time with a fraction of a second that has more than nine digits") if @exact
  end

  DAYNAMES.each_with_index do |n, i|
    define_method(:"#{n.downcase}?") { wday == i }
  end

  def to_a
    f = __fields
    [f[5], f[4], f[3], f[2], f[1], f[0], f[6], f[7], @dst, @zone]
  end

  def deconstruct_keys(keys)
    h = { year: year, month: month, day: day, yday: yday, wday: wday, hour: hour, min: min, sec: sec,
          subsec: subsec, dst: dst?, zone: zone }
    keys ? h.select { |k, _| keys.include?(k) } : h
  end

  def hash; @ns.hash; end
  def eql?(o); o.is_a?(Time) && o.__ns == @ns; end
  def __ns; @ns; end
  def __exact?; @exact; end

  def <=>(o)
    return @ns <=> o.__ns if o.is_a?(Time)
    nil
  end

  def ==(o)
    o.is_a?(Time) && o.__ns == @ns
  end

  def +(x)
    raise TypeError, "time + time?" if x.is_a?(Time)
    d, ex = Time.__to_ns(x)
    __same_zone(@ns + d, @exact || ex)
  end

  def -(x)
    if x.is_a?(Time)
      d = @ns - x.__ns
      return d.div(NS) + (d % NS) / 1e9 if d >= 0
      return -((-d).div(NS) + ((-d) % NS) / 1e9)
    end
    d, ex = Time.__to_ns(x)
    __same_zone(@ns - d, @exact || ex)
  end

  def __same_zone(ns, ex = false)
    case @mode
    when :utc then Time.__new(ns, :utc, 0, "UTC", ex)
    when :fixed then Time.__new(ns, :fixed, @off, nil, ex)
    else Time.__new(ns, :local, nil, nil, ex)
    end
  end

  def utc
    __init(@ns, :utc, 0, "UTC", @exact)
    self
  end
  alias gmtime utc

  def getutc; Time.__new(@ns, :utc, 0, "UTC", @exact); end
  alias getgm getutc

  def localtime(zone = nil)
    mode, off = Time.__parse_zone(zone)
    __init(@ns, mode, off, mode == :utc ? "UTC" : nil, @exact)
    self
  end

  def getlocal(zone = nil)
    mode, off = Time.__parse_zone(zone)
    Time.__new(@ns, mode, off, mode == :utc ? "UTC" : nil, @exact)
  end

  def round(nd = 0)
    __round(nd) { |n, unit| (n + unit / 2) / unit * unit }
  end

  def floor(nd = 0)
    __round(nd) { |n, unit| n / unit * unit }
  end

  def ceil(nd = 0)
    __round(nd) { |n, unit| -(-n / unit) * unit }
  end

  def __round(nd)
    raise ArgumentError, "negative ndigits given" if nd < 0
    return self if nd >= 9
    unit = 10 ** (9 - nd)
    sec = @ns.div(NS) * NS
    __same_zone(sec + yield(@ns - sec, unit))
  end

  def to_time; self; end

  def zone_name_for_inspect; @mode == :utc ? "UTC" : strftime("%z"); end

  def to_s
    strftime(@mode == :utc ? "%Y-%m-%d %H:%M:%S UTC" : "%Y-%m-%d %H:%M:%S %z")
  end

  def inspect
    __exact!
    n = @ns % NS
    frac = n == 0 ? "" : "." + format("%09d", n).sub(/0+\z/, "")
    strftime("%Y-%m-%d %H:%M:%S") + frac + (@mode == :utc ? " UTC" : strftime(" %z"))
  end

  def iso8601(frac = 0)
    s = strftime("%Y-%m-%dT%H:%M:%S")
    s += "." + format("%09d", nsec)[0, frac].ljust(frac, "0") if frac > 0
    s + (utc? ? "Z" : strftime("%:z"))
  end
  alias xmlschema iso8601

  def tv_sec; to_i; end

  # ---- strftime
  def strftime(fmt)
    raise TypeError, "no implicit conversion of #{fmt.nil? ? 'nil' : fmt.class} into String" unless fmt.__native_respond_to?(:to_str)
    fmt = fmt.to_str
    out = +""
    i = 0
    n = fmt.size
    while i < n
      c = fmt[i]
      if c != "%"
        out << c
        i += 1
        next
      end
      j = i + 1
      flags = +""
      while j < n && "-_0^#".include?(fmt[j])
        flags << fmt[j]
        j += 1
      end
      width = +""
      while j < n && fmt[j] >= "0" && fmt[j] <= "9"
        width << fmt[j]
        j += 1
      end
      colons = 0
      while j < n && fmt[j] == ":"
        colons += 1
        j += 1
      end
      # %E and %O modifiers: only before some letters
      if j < n && (fmt[j] == "E" || fmt[j] == "O") && j + 1 < n && ((fmt[j] == "E" && "cCxXyY".include?(fmt[j + 1])) || (fmt[j] == "O" && "deHkIlmMSuUVwWy".include?(fmt[j + 1])))
        j += 1
      end
      conv = fmt[j]
      if conv.nil? || (colons > 0 && conv != "z")
        raise ArgumentError, "invalid format: #{fmt}"
      end
      piece = __conv(conv, flags, width.empty? ? nil : width.to_i, colons)
      if piece.nil?
        piece = fmt[i..j]
      end
      out << piece
      i = j + 1
    end
    out
  end

  def __pad(s, flags, width, default_pad, default_width)
    pad = default_pad
    pad = " " if flags.include?("_")
    pad = "0" if flags.include?("0")
    w = width || default_width
    return s if flags.include?("-")
    return s if s.size >= w
    neg = s.start_with?("-")
    if neg && pad == "0"
      "-" + s[1..-1].rjust(w - 1, "0")
    else
      s.rjust(w, pad)
    end
  end

  def __num(v, flags, width, default_pad, default_width)
    __pad(v.to_s, flags, width, default_pad, default_width)
  end

  def __text(s, flags, width)
    s = s.upcase if flags.include?("^") || flags.include?("#")
    return s if flags.include?("-")
    w = width || 0
    s.size >= w ? s : s.rjust(w, flags.include?("0") ? "0" : " ")
  end

  def __conv(c, flags, width, colons)
    f = __fields
    case c
    when "Y"
      y = f[0]
      if flags.empty? && width.nil?
        (y < 0 ? "-" : "") + y.abs.to_s.rjust(4, "0")
      else
        __pad(y.to_s, flags, width, "0", 4)
      end
    when "C" then __num(f[0].div(100), flags, width, "0", 2)
    when "y" then __num(f[0] % 100, flags, width, "0", 2)
    when "m" then __num(f[1], flags, width, "0", 2)
    when "B" then __text(MONTHNAMES[f[1] - 1], flags, width)
    when "b", "h" then __text(MONTHNAMES[f[1] - 1][0, 3], flags, width)
    when "d" then __num(f[2], flags, width, "0", 2)
    when "e" then __num(f[2], flags, width, " ", 2)
    when "j" then __num(f[7], flags, width, "0", 3)
    when "H" then __num(f[3], flags, width, "0", 2)
    when "k" then __num(f[3], flags, width, " ", 2)
    when "I" then __num((f[3] % 12).zero? ? 12 : f[3] % 12, flags, width, "0", 2)
    when "l" then __num((f[3] % 12).zero? ? 12 : f[3] % 12, flags, width, " ", 2)
    when "M" then __num(f[4], flags, width, "0", 2)
    when "S" then __num(f[5], flags, width, "0", 2)
    when "L", "N"
      digits = width || (c == "L" ? 3 : 9)
      s = format("%09d", nsec)
      digits <= 9 ? s[0, digits] : s.ljust(digits, "0")
    when "z"
      off = @off
      sign = off < 0 ? "-" : "+"
      a = off.abs
      hh, mm, ss = a / 3600, a % 3600 / 60, a % 60
      body = case colons
             when 0 then format("%02d%02d", hh, mm)
             when 1 then format("%02d:%02d", hh, mm)
             when 2 then format("%02d:%02d:%02d", hh, mm, ss)
             else ss != 0 ? format("%02d:%02d:%02d", hh, mm, ss) : (mm != 0 ? format("%02d:%02d", hh, mm) : format("%02d", hh))
             end
      w = width || 0
      if flags.include?("_")
        s = sign + body.sub(/\A0/, "")
        w = (width || (body.size + 1))
        return s.size >= w ? s : s.rjust(w, " ")
      end
      total = sign.size + body.size
      total >= w ? sign + body : sign + body.rjust(w - 1, "0")
    when "Z"
      z = @zone.to_s
      z = z.downcase if flags.include?("#")
      __text(z, flags.delete("#"), width)
    when "A" then __text(DAYNAMES[f[6]], flags, width)
    when "a" then __text(DAYNAMES[f[6]][0, 3], flags, width)
    when "u" then __num(f[6] == 0 ? 7 : f[6], flags, width, "0", 1)
    when "w" then __num(f[6], flags, width, "0", 1)
    when "p"
      s = f[3] < 12 ? "AM" : "PM"
      s = s.downcase if flags.include?("#")
      __text(s, flags.delete("#"), width)
    when "P" then __text(f[3] < 12 ? "am" : "pm", flags, width)
    when "s" then __num(to_i, flags, width, "0", 1)
    when "n" then "\n"
    when "t" then "\t"
    when "%" then "%"
    when "U" then __num((f[7] - 1 + 7 - f[6]) / 7, flags, width, "0", 2)
    when "W" then __num((f[7] - 1 + 7 - (f[6] - 1) % 7) / 7, flags, width, "0", 2)
    when "G", "g", "V"
      y, w = __iso_week
      case c
      when "G" then __num(y, flags, width, "0", 4)
      when "g" then __num(y % 100, flags, width, "0", 2)
      else __num(w, flags, width, "0", 2)
      end
    when "c" then __text(strftime("%a %b %e %H:%M:%S %Y"), flags, width)
    when "D", "x" then __text(strftime("%m/%d/%y"), flags, width)
    when "F" then __text(strftime("%Y-%m-%d"), flags, width)
    when "v" then __text(strftime("%e-%^b-%4Y"), flags, width)
    when "X", "T" then __text(strftime("%H:%M:%S"), flags, width)
    when "r" then __text(strftime("%I:%M:%S %p"), flags, width)
    when "R" then __text(strftime("%H:%M"), flags, width)
    end
  end

  def __iso_week
    f = __fields
    wd = f[6] == 0 ? 7 : f[6]
    w = (f[7] - wd + 10) / 7
    y = f[0]
    if w < 1
      y -= 1
      w = Time.__weeks_in(y)
    elsif w > Time.__weeks_in(y)
      y += 1
      w = 1
    end
    [y, w]
  end

  class << self
    def __weeks_in(y)
      jan1 = (__days(y, 1, 1) + 4) % 7
      (jan1 == 4 || (jan1 == 3 && __leap?(y))) ? 53 : 52
    end
  end
end

# ------------------------------------------------------------------ constants that Ruby autoloads

class Object
  def self.const_missing(name)
    super
  end
end

class Module
  def const_missing(name)
    full = (self == Object ? name.to_s : "#{self}::#{name}")
    if Host.cruby_has?("c", full)
      Host.rpc("note_missing", "constant #{full}")
      raise NameError.new("uninitialized constant #{full} (it is in Ruby, but not in the built-in Ruby: set WEI_RUBY=host to use the computer's Ruby)", name)
    end
    e = NameError.new("uninitialized constant #{full}", name)
    e.instance_variable_set(:@receiver, self)
    raise e
  end
end

class Object
  # Ruby's spelling of the NoMethodError and NameError of mruby, and the tell for Go
  # when the missing method is one that Ruby has.
  def method_missing(name, *args, &blk)
    sname = name.to_s
    cls = self.class
    desc = __describe
    if __native_respond_to?(name, true)
      kind = protected_methods.include?(name) ? "protected" : "private"
      e = NoMethodError.new("#{kind} method '#{sname}' called for #{desc}", name, args)
      e.instance_variable_set(:@receiver, self)
      raise e
    end
    if Host.ruby_method?(self, sname)
      Host.rpc("note_missing", "method #{cls}##{sname}")
      e = NoMethodError.new("undefined method '#{sname}' for #{desc} (Ruby has it, the built-in Ruby does not: set WEI_RUBY=host to use the computer's Ruby)", name, args)
      e.instance_variable_set(:@receiver, self)
      raise e
    end
    if args.empty? && blk.nil? && __vcall?(sname)
      e = NameError.new("undefined local variable or method '#{sname}' for #{desc}", name)
    else
      e = NoMethodError.new("undefined method '#{sname}' for #{desc}", name, args)
    end
    e.instance_variable_set(:@receiver, self)
    raise e
  end

  # Whether the source at the place of the call wrote the name on its own (a variable or a call
  # without receiver, arguments or parentheses): Ruby raises a NameError then.
  def __vcall?(sname)
    f = Host.user_locs.first
    return false unless f
    @@__lines ||= {}
    lines = (@@__lines[f[0]] ||= (File.read(f[0]).lines rescue []))
    line = lines[f[1] - 1].to_s
    return false if line.include?(".#{sname}") && !line.match?(/(?<![\w.:@$&])#{Regexp.escape(sname)}(?![\w?!=(])/)
    line.match?(/(?<![\w.:@$&])#{Regexp.escape(sname)}(?![\w?!=(])/)
  end

  def __describe
    if nil?
      "nil"
    elsif equal?(true)
      "true"
    elsif equal?(false)
      "false"
    elsif is_a?(Class)
      "class #{self}"
    elsif is_a?(Module)
      "module #{self}"
    elsif to_s == "main" && instance_of?(Object)
      "main"
    else
      n = self.class
      "an instance of #{n.name || n.to_s}"
    end
  end
end

class NameError
  def receiver
    @receiver
  end
end

# Ruby's functions of Kernel are private methods of every object, and public methods of Kernel.
module Kernel
  module_function :raise, :fail, :warn, :abort, :puts, :print, :putc, :printf, :p, :pp, :gets, :readlines, :sleep, :at_exit,
                  :trap, :autoload, :fork, :srand, :caller, :caller_locations, :exit, :exit!, :system, :`, :exec, :spawn,
                  :open, :select, :require, :require_relative, :load, :gem, :__run
  private :__dir__
end

# Asking mruby about a method, a constant... that Ruby has and mruby has not answers "no", and the
# Vagrantfile may take another way because of it: that is a reason for another Ruby, as a call is.
module Kernel
  def respond_to?(name, include_all = false)
    r = __native_respond_to?(name, include_all)
    Host.note_method(self, name) unless r
    r
  end

  alias_method :__native_method, :method
  def method(name)
    __native_method(name)
  rescue NameError
    Host.note_method(self, name)
    raise
  end
end

class Module
  %i[method_defined? public_method_defined? private_method_defined? protected_method_defined?].select { |m| method_defined?(m) }.each do |m|
    nm = :"__native_#{m}"
    alias_method nm, m
    define_method(m) do |name, *inherit|
      r = __send__(nm, name, *inherit)
      Host.note_instance_method(self, name) unless r
      r
    end
  end

  alias_method :__native_instance_method, :instance_method
  def instance_method(name)
    __native_instance_method(name)
  rescue NameError
    Host.note_instance_method(self, name)
    raise
  end

  alias_method :__native_const_defined?, :const_defined?
  def const_defined?(name, inherit = true)
    r = __native_const_defined?(name, inherit)
    Host.note_constant(self, name) unless r
    r
  end
end

# ------------------------------------------------------------------ Strings of several bytes per character

# mruby's String methods tr, delete, count, squeeze and insert work on bytes, and format pads
# by bytes. Ruby does these by characters.
class String
  alias_method :__native_tr, :tr
  alias_method :__native_tr_s, :tr_s
  alias_method :__native_delete, :delete
  alias_method :__native_count, :count
  alias_method :__native_squeeze, :squeeze
  alias_method :__native_insert, :insert
  alias_method :__native_inspect, :inspect

  def __multibyte?
    bytesize != length
  end

  # The characters that a tr-style specification stands for: ranges, "^" and "\" as in Ruby.
  def self.__charset(spec)
    neg = spec.length > 1 && spec[0] == "^"
    cs = spec.chars
    cs.shift if neg
    set = []
    i = 0
    while i < cs.size
      c = cs[i]
      if c == "\\" && i + 1 < cs.size
        c = cs[i + 1]
        i += 1
      elsif cs[i + 1] == "-" && i + 2 < cs.size
        a = c.ord
        z = cs[i + 2].ord
        raise ArgumentError, "invalid range \"#{c}-#{cs[i + 2]}\" in string transliteration" if a > z
        (a..z).each { |o| set << o.chr(Encoding::UTF_8) }
        i += 3
        next
      end
      set << c
      i += 1
    end
    [set, neg]
  end

  def self.__in_all?(specs, ch)
    specs.all? do |set, neg|
      neg ? !set.include?(ch) : set.include?(ch)
    end
  end

  def tr(from, to)
    return __native_tr(from, to) if !__multibyte? && !from.__multibyte? && !to.__multibyte?
    __tr(from, to, false)
  end

  def tr_s(from, to)
    return __native_tr_s(from, to) if !__multibyte? && !from.__multibyte? && !to.__multibyte?
    __tr(from, to, true)
  end

  def __tr(from, to, squeeze)
    fset, neg = String.__charset(from)
    tset, = String.__charset(to)
    out = +""
    last = nil
    chars.each do |c|
      idx = fset.index(c)
      hit = neg ? idx.nil? : !idx.nil?
      if hit
        r = if tset.empty?
              ""
            elsif neg
              tset.last
            else
              tset[idx] || tset.last
            end
        next if squeeze && last == r
        out << r
        last = r
      else
        out << c
        last = nil
      end
    end
    out
  end

  def tr!(from, to)
    r = tr(from, to)
    r == self ? nil : replace(r)
  end

  def tr_s!(from, to)
    r = tr_s(from, to)
    r == self ? nil : replace(r)
  end

  def delete(*specs)
    raise ArgumentError, "wrong number of arguments (given 0, expected 1+)" if specs.empty?
    return __native_delete(*specs) if !__multibyte? && specs.none? { |x| x.__multibyte? }
    sets = specs.map { |x| String.__charset(x) }
    chars.reject { |c| String.__in_all?(sets, c) }.join
  end

  def delete!(*specs)
    r = delete(*specs)
    r == self ? nil : replace(r)
  end

  def count(*specs)
    raise ArgumentError, "wrong number of arguments (given 0, expected 1+)" if specs.empty?
    return __native_count(*specs) if !__multibyte? && specs.none? { |x| x.__multibyte? }
    sets = specs.map { |x| String.__charset(x) }
    chars.count { |c| String.__in_all?(sets, c) }
  end

  def squeeze(*specs)
    return __native_squeeze(*specs) if !__multibyte? && specs.none? { |x| x.__multibyte? }
    sets = specs.map { |x| String.__charset(x) }
    out = +""
    last = nil
    chars.each do |c|
      next if c == last && (sets.empty? || String.__in_all?(sets, c))
      out << c
      last = c
    end
    out
  end

  def squeeze!(*specs)
    r = squeeze(*specs)
    r == self ? nil : replace(r)
  end

  def insert(idx, str)
    return __native_insert(idx, str) if !__multibyte?
    n = length
    raise IndexError, "index #{idx} out of string" if idx > n || idx < -n - 1
    idx += n + 1 if idx < 0
    replace(self[0, idx].to_s + str + self[idx..].to_s)
  end

  def concat(*strs)
    strs.each { |x| self << x }
    self
  end

  def lines(sep = $/, chomp: false)
    return each_line(sep, chomp: chomp).to_a
  end

  def each_line(sep = $/, chomp: false, &blk)
    return to_enum(:each_line, sep, chomp: chomp) unless blk
    if sep.nil?
      blk.call(dup)
      return self
    end
    paragraph = sep == ""
    sep = "\n\n" if paragraph
    rest = self
    until rest.empty?
      i = rest.index(sep)
      if i.nil?
        line = rest
        rest = ""
      else
        e = i + sep.length
        if paragraph
          e += 1 while rest[e] == "\n"
        end
        line = rest[0, e]
        rest = rest[e..] || ""
      end
      line = line.chomp(paragraph ? "\n\n" : sep) if chomp
      line = line.chomp("\n") if chomp && paragraph
      blk.call(line)
    end
    self
  end

  def inspect
    if !bytes.any? { |b| b >= 0x80 || b < 0x20 || b == 0x7f }
      return __native_inspect()
    end
    Host.rpc("inspect_str", self, encoding == Encoding::BINARY)
  end

  def dump
    out = +'"'
    each_char do |c|
      o = c.ord
      out << case c
             when '"' then '\\"'
             when "\\" then "\\\\"
             when "\n" then "\\n"
             when "\r" then "\\r"
             when "\t" then "\\t"
             when "\f" then "\\f"
             when "\v" then "\\v"
             when "\b" then "\\b"
             when "\a" then "\\a"
             when "\e" then "\\e"
             else
               if o < 0x20 || o == 0x7f then format("\\x%02X", o)
               elsif o < 0x80 then c
               elsif o > 0xffff then format("\\u{%X}", o)
               else format("\\u%04X", o)
               end
             end
    end
    out << '"'
  end
end

module Kernel
  alias_method :__native_format, :format

  # Ruby's format: the conversions of numbers are mruby's; the padding of strings is by character.
  def format(fmt, *args)
    fmt = fmt.to_str unless fmt.is_a?(String)
    named = args.size == 1 && args[0].is_a?(Hash) ? args[0] : nil
    pos = 0
    nextarg = lambda do
      raise ArgumentError, "too few arguments" if pos >= args.size
      pos += 1
      args[pos - 1]
    end
    out = +""
    i = 0
    n = fmt.length
    while i < n
      c = fmt[i]
      if c != "%"
        j = fmt.index("%", i) || n
        out << fmt[i, j - i]
        i = j
        next
      end
      i += 1
      raise ArgumentError, "incomplete format specifier; use %% (double %) instead" if i >= n
      flags = +""
      width = nil
      prec = nil
      arg = nil
      have_arg = false
      loop do
        ch = fmt[i]
        if "-+ 0#".include?(ch) && ch != ""
          flags << ch
          i += 1
        elsif ch == "<" || ch == "{"
          close = ch == "<" ? ">" : "}"
          e = fmt.index(close, i)
          raise ArgumentError, "malformed name - unmatched parenthesis" unless e
          key = fmt[i + 1, e - i - 1].to_sym
          raise ArgumentError, "one hash required" unless named
          unless named.key?(key)
            raise KeyError, "key#{ch == "<" ? "<" + key.to_s + ">" : "{" + key.to_s + "}"} not found" if named.default.nil? && named.default_proc.nil?
          end
          arg = named[key]
          have_arg = true
          i = e + 1
          if ch == "{"
            str = arg.to_s
            str = str[0, prec] if prec
            out << Kernel.__pad(str, width, flags.include?("-"))
            have_arg = :done
            break
          end
        elsif ch == "*"
          width = nextarg.call
          if width < 0
            flags << "-"
            width = -width
          end
          i += 1
        elsif ch =~ /\A\d\z/
          j = i
          j += 1 while fmt[j] =~ /\A\d\z/
          num = fmt[i, j - i].to_i
          if fmt[j] == "$"
            arg = args[num - 1]
            have_arg = true
            i = j + 1
          else
            width = num
            i = j
          end
        elsif ch == "."
          i += 1
          if fmt[i] == "*"
            prec = nextarg.call
            i += 1
          else
            j = i
            j += 1 while fmt[j] =~ /\A\d\z/
            prec = fmt[i, j - i].to_i
            i = j
          end
        else
          break
        end
      end
      next if have_arg == :done
      conv = fmt[i]
      i += 1
      raise ArgumentError, "incomplete format specifier; use %% (double %) instead" if conv.nil?
      if conv == "%"
        out << "%"
        next
      end
      if conv == "\n" || conv == "\0"
        out << "%" << conv
        next
      end
      arg = nextarg.call unless have_arg
      case conv
      when "s", "p"
        str = conv == "s" ? arg.to_s : arg.inspect
        str = str[0, prec] if prec
        out << Kernel.__pad(str, width, flags.include?("-"))
      when "c"
        str = arg.is_a?(String) ? arg[0].to_s : arg.to_i.chr(Encoding::UTF_8)
        out << Kernel.__pad(str, width, flags.include?("-"))
      when "a", "A"
        Host.missing!("format %a")
      when "d", "i", "u", "f", "e", "E", "g", "G", "x", "X", "o", "b", "B"
        spec = "%" + flags.delete("-0") + (prec ? "." + prec.to_s : "") + conv
        if "diuxXobB".include?(conv)
          arg = case arg
                when Integer then arg
                when Float
                  raise FloatDomainError, arg.to_s if arg.nan? || arg.infinite?
                  arg.floor
                when String then Integer(arg)
                when nil then raise TypeError, "can't convert nil into Integer"
                else arg.to_i
                end
          if arg.is_a?(Integer) && (arg > 4611686018427387903 || arg < -4611686018427387904)
            Host.missing!("format of a big Integer") unless conv == "d" || conv == "i" || conv == "u"
            body = arg.abs.to_s
            body = body.rjust(prec, "0") if prec
            sign = arg < 0 ? "-" : (flags.include?("+") ? "+" : (flags.include?(" ") ? " " : ""))
            out << Kernel.__pad_num(sign, body, width, flags, prec.nil?)
            next
          end
        else
          arg = case arg
                when Float, Integer then arg.to_f
                when String then Float(arg)
                when nil then raise TypeError, "can't convert nil into Float"
                else arg.to_f
                end
        end
        arg = arg.__printf_value(conv, prec || 6) if arg.is_a?(Float) && "feEgG".include?(conv)
        body = Kernel.__native_format_one(spec, arg)
        if width && body.length < width
          sign = body[/\A[-+ ]/].to_s
          rest = body[sign.size..]
          zero_ok = flags.include?("0") && !flags.include?("-") && !(arg.is_a?(Float) && (arg.nan? || arg.infinite?)) && !("diuxXobB".include?(conv) && prec)
          out << Kernel.__pad_num(sign, rest, width, flags, zero_ok)
        else
          out << body
        end
      else
        raise ArgumentError, "malformed format string - %#{conv}"
      end
    end
    out
  end
  alias_method :sprintf, :format

  def self.__native_format_one(spec, arg)
    Kernel.instance_method(:__native_format).bind(self).call(spec, arg)
  rescue NoMethodError, TypeError
    __send__(:__native_format, spec, arg)
  end

  # sign + digits padded to width: with zeros between them for the 0 flag.
  def self.__pad_num(sign, body, width, flags, zero_ok)
    len = sign.length + body.length
    return sign + body if width.nil? || len >= width
    if flags.include?("-")
      sign + body + " " * (width - len)
    elsif flags.include?("0") && zero_ok
      pre = body[/\A0[xXbB]/].to_s
      sign + pre + "0" * (width - len) + body[pre.size..]
    else
      " " * (width - len) + sign + body
    end
  end

  def self.__pad(str, width, left)
    return str if width.nil? || str.length >= width
    left ? str + " " * (width - str.length) : " " * (width - str.length) + str
  end

  module_function :format, :sprintf
end

class String
  def %(args)
    case args
    when Array then format(self, *args)
    else format(self, args)
    end
  end
end

# Integer() and Float() as in Ruby: exception:, the messages, and strings like "0x1f" or "1_000".
module Kernel
  def Integer(arg, base = nil, exception: true)
    r = __integer(arg, base)
    r
  rescue ArgumentError, TypeError => e
    raise e if exception
    nil
  end

  def __integer(arg, base)
    case arg
    when Integer
      raise ArgumentError, "base specified for non string value" if base
      arg
    when Float
      raise FloatDomainError, arg.to_s if arg.nan? || arg.infinite?
      arg.to_i
    when String
      str = arg.strip
      bad = ArgumentError.new("invalid value for Integer(): #{arg.inspect}")
      raise bad if str.empty? || str.include?("\0")
      neg = false
      if str[0] == "-" || str[0] == "+"
        neg = str[0] == "-"
        str = str[1..]
      end
      b = base || 10
      if str =~ /\A0([xX])/ && (b == 16 || base.nil?)
        b = 16
        str = str[2..]
      elsif str =~ /\A0([bB])/ && (b == 2 || base.nil?)
        b = 2
        str = str[2..]
      elsif str =~ /\A0([oO])/ && (b == 8 || base.nil?)
        b = 8
        str = str[2..]
      elsif str =~ /\A0\d/ && base.nil?
        b = 8
        str = str[1..]
      end
      raise bad if str.empty? || str.start_with?("_") || str.end_with?("_") || str.include?("__")
      digits = str.delete("_").downcase
      raise bad unless digits.chars.all? { |c| (v = c.to_i(36)) < b && (c =~ /[0-9a-z]/) }
      v = digits.to_i(b)
      neg ? -v : v
    when nil
      raise TypeError, "can't convert nil into Integer"
    else
      if arg.__native_respond_to?(:to_int)
        arg.to_int
      elsif arg.__native_respond_to?(:to_i)
        arg.to_i
      else
        raise TypeError, "can't convert #{arg.class} into Integer"
      end
    end
  end

  def Float(arg, exception: true)
    case arg
    when Float then arg
    when Integer then arg.to_f
    when String
      str = arg.strip
      raise ArgumentError, "invalid value for Float(): #{arg.inspect}" unless str =~ /\A[-+]?(\d[\d_]*)(\.\d[\d_]*)?([eE][-+]?\d+)?\z/ || str =~ /\A[-+]?0[xX][0-9a-fA-F]+\z/
      raise ArgumentError, "invalid value for Float(): #{arg.inspect}" if str.include?("__") || str.end_with?("_")
      str =~ /\A[-+]?0[xX]/ ? Integer(str).to_f : str.delete("_").to_f
    when nil then raise TypeError, "can't convert nil into Float"
    else
      raise TypeError, "can't convert #{arg.class} into Float" unless arg.__native_respond_to?(:to_f)
      arg.to_f
    end
  rescue ArgumentError, TypeError => e
    raise e if exception
    nil
  end

  module_function :Integer, :Float, :__integer
end

class Integer
  alias_method :__native_chr, :chr

  def chr(enc = nil)
    return __native_chr if enc.nil? && self < 256
    raise RangeError, "#{self} out of char range" if self < 0 || self > 0x10ffff
    [self].pack("U")
  end
end

class String
  GRAPHEME_JOINERS = [0x200d, 0xfe0f, 0xfe0e]

  def grapheme_clusters
    if chars.any? { |c| o = c.ord; o >= 0x300 && (o < 0x370 || GRAPHEME_JOINERS.include?(o) || (o >= 0x1f3fb && o <= 0x1f3ff) || (o >= 0x1f1e6 && o <= 0x1f1ff) || (o >= 0x3099 && o <= 0x309a) || (o >= 0x20d0 && o <= 0x20ff)) }
      Host.missing!("String#grapheme_clusters of combining characters")
    end
    chars
  end

  def each_grapheme_cluster(&blk)
    return grapheme_clusters.each unless blk
    grapheme_clusters.each(&blk)
    self
  end

  def unicode_normalize(form = :nfc)
    return dup if bytes.all? { |b| b < 0x80 }
    Host.missing!("String#unicode_normalize")
  end
end

# ------------------------------------------------------------------ files, more

class Dir
  def children
    entries.reject { |e| e == "." || e == ".." }
  end

  def each_child(&blk)
    return children.each unless blk
    children.each(&blk)
    self
  end
end

class << ENV
  def values_at(*keys)
    keys.map { |k| self[k] }
  end

  # The strings that ENV gives are marked with the variable they came from (Host.env_name_of): `i.parameter "x", ENV["X"]` is
  # `from_env: "X"`, and a value that is not given as text but is read where it is used (a secret, in a later version) stays out of the
  # Vagrantfile's own strings. The mark is on this string only: a copy, a slice, a concatenation or an interpolation has none.
  alias_method :__native_aref, :[]
  def [](key)
    v = __native_aref(key)
    v.nil? ? nil : Host.mark_env(v.dup, key.to_s)
  end

  def fetch(key, *args, &blk)
    raise ArgumentError, "wrong number of arguments (given #{args.size + 1}, expected 1..2)" if args.size > 1
    v = __native_aref(key)
    return Host.mark_env(v.dup, key.to_s) unless v.nil?
    return blk.call(key) if blk
    return args[0] unless args.empty?
    raise KeyError, "key not found: #{key.inspect}"
  end
end

class IO
  class << self
    def readlines(path, *args, **kw)
      File.readlines(path, *args, **kw)
    end
  end
end

class File
  class << self
    alias_method :__native_open, :open
    alias_method :__native_new, :new

    # "r:UTF-8" and encoding: say what Ruby would do anyway for UTF-8 and binary files.
    def __open_args(args, kw)
      mode = args[0]
      if mode.is_a?(String) && mode.include?(":")
        m, enc = mode.split(":", 2)
        __check_enc(enc)
        args = [m] + args[1..-1]
      end
      kw = kw.dup
      %i[encoding external_encoding internal_encoding].each do |k|
        __check_enc(kw.delete(k)) if kw.key?(k)
      end
      if kw.key?(:mode)
        args = [kw.delete(:mode)] + args
        args = [args[0]] + args[2..-1] if args.size > 1 && !args[1].is_a?(Integer) && !args[1].is_a?(String) && false
      end
      kw.delete(:textmode)
      kw.delete(:binmode)
      unless kw.empty?
        Host.missing!("File.open option #{kw.keys.first}")
      end
      [args, kw]
    end

    def __check_enc(enc)
      e = enc.to_s.split(":").first.to_s.upcase
      return if e.empty? || e == "UTF-8" || e == "BINARY" || e == "ASCII-8BIT" || e == "BOM|UTF-8" && false
      Host.missing!("File encoding #{enc}")
    end

    def open(path, *args, **kw, &blk)
      args, kw = __open_args(args, kw)
      __native_open(path, *args, &blk)
    end

    def new(path, *args, **kw)
      args, kw = __open_args(args, kw)
      __native_new(path, *args)
    end

    alias_method :__native_read, :read

    def read(path, length = nil, offset = nil, **kw)
      if kw.empty? && length.nil? && offset.nil?
        return __native_read(path)
      end
      mode = kw[:mode] || "r"
      args, = __open_args([mode], kw.reject { |k, _| k == :mode })
      File.__native_open(path, *args) do |f|
        f.seek(offset) if offset
        length ? f.read(length) : f.read
      end
    end

    alias_method :__native_write, :write

    def write(path, data, offset_or_mode = nil, perm = nil, **kw)
      if offset_or_mode.is_a?(Integer)
        data = data.to_s
        File.open(path, File.exist?(path) ? "r+" : "w") do |f|
          f.seek(offset_or_mode)
          f.write(data)
        end
        return data.bytesize
      end
      __native_write(path, data, offset_or_mode, perm, **kw)
    end
  end
end

class IO
  class << self
    # Only reading from a command: the command runs to its end first.
    def popen(*args, &blk)
      env = args.first.is_a?(Hash) ? args.shift : nil
      cmd = args.shift
      mode = args.first.is_a?(String) ? args.shift : "r"
      Host.missing!("IO.popen for writing") unless mode == "r"
      Host.missing!("IO.popen with a command array and options") if cmd.is_a?(Array) && cmd.last.is_a?(Hash)
      out = Kernel.__run("capture", cmd.is_a?(Array) ? cmd : cmd.to_s, env, {})[1]
      require "stringio"
      io = StringIO.new(out)
      return io unless blk
      blk.call(io)
    end
  end
end

class Random
  alias_method :__native_initialize, :initialize

  def initialize(seed = nil)
    Host.missing!("Random.new with a seed (Ruby's numbers for a seed are not the built-in Ruby's)") unless seed.nil?
    __native_initialize
  end

  class << self
    def srand(seed = nil)
      Host.missing!("Random.srand with a seed") unless seed.nil?
      0
    end

    def new_seed
      Host.rpc("random", 16).unpack("C*").inject(0) { |a, b| a * 256 + b }
    end
  end
end

# ------------------------------------------------------------------ dig

module Host
  def self.dig(obj, key, rest)
    v = obj[key]
    return v if rest.empty? || v.nil?
    raise TypeError, "#{v.class} does not have #dig method" unless v.__native_respond_to?(:dig)
    v.dig(*rest)
  end
end

class Array
  def dig(key, *rest)
    Host.dig(self, key, rest)
  end
end

class Hash
  def dig(key, *rest)
    Host.dig(self, key, rest)
  end
end

# ------------------------------------------------------------------ frozen errors

class FrozenError
  attr_reader :receiver
end

# ------------------------------------------------------------------ Errno messages

# CRuby words a failed file system call "No such file or directory @ rb_sysopen - path". The
# calls here fail with their own words, so the errors of these methods are raised again in
# CRuby's.
class SystemCallError
  # [number, strerror] on Linux, by name. (WASI numbers its errors differently.)
  ERRNO_TABLE = {
    "EPERM" => [1, "Operation not permitted"], "ENOENT" => [2, "No such file or directory"], "ESRCH" => [3, "No such process"],
    "EINTR" => [4, "Interrupted system call"], "EIO" => [5, "Input/output error"], "ENXIO" => [6, "No such device or address"],
    "E2BIG" => [7, "Argument list too long"], "ENOEXEC" => [8, "Exec format error"], "EBADF" => [9, "Bad file descriptor"],
    "ECHILD" => [10, "No child processes"], "EAGAIN" => [11, "Resource temporarily unavailable"], "ENOMEM" => [12, "Cannot allocate memory"],
    "EACCES" => [13, "Permission denied"], "EFAULT" => [14, "Bad address"], "EBUSY" => [16, "Device or resource busy"],
    "EEXIST" => [17, "File exists"], "EXDEV" => [18, "Invalid cross-device link"], "ENODEV" => [19, "No such device"],
    "ENOTDIR" => [20, "Not a directory"], "EISDIR" => [21, "Is a directory"], "EINVAL" => [22, "Invalid argument"],
    "ENFILE" => [23, "Too many open files in system"], "EMFILE" => [24, "Too many open files"], "ENOTTY" => [25, "Inappropriate ioctl for device"],
    "EFBIG" => [27, "File too large"], "ENOSPC" => [28, "No space left on device"], "ESPIPE" => [29, "Illegal seek"],
    "EROFS" => [30, "Read-only file system"], "EMLINK" => [31, "Too many links"], "EPIPE" => [32, "Broken pipe"],
    "EDOM" => [33, "Numerical argument out of domain"], "ERANGE" => [34, "Numerical result out of range"],
    "ENAMETOOLONG" => [36, "File name too long"], "ENOSYS" => [38, "Function not implemented"], "ENOTEMPTY" => [39, "Directory not empty"],
    "ELOOP" => [40, "Too many levels of symbolic links"], "ETIMEDOUT" => [110, "Connection timed out"],
    "ECONNREFUSED" => [111, "Connection refused"], "ECONNRESET" => [104, "Connection reset by peer"], "EADDRINUSE" => [98, "Address already in use"],
    "ENOTSUP" => [95, "Operation not supported"], "EHOSTUNREACH" => [113, "No route to host"], "ENETUNREACH" => [101, "Network is unreachable"],
    "ENOTCONN" => [107, "Transport endpoint is not connected"], "EPROTO" => [71, "Protocol error"], "EOVERFLOW" => [75, "Value too large for defined data type"],
    "ENOLCK" => [37, "No locks available"], "EDEADLK" => [35, "Resource deadlock avoided"], "ENOTBLK" => [15, "Block device required"],
    "ETXTBSY" => [26, "Text file busy"], "EDQUOT" => [122, "Disk quota exceeded"], "ESTALE" => [116, "Stale file handle"],
  }

  def initialize(msg = nil, errno = nil)
    name = self.class.name.to_s.split("::").last
    ent = ERRNO_TABLE[name]
    if ent
      @errno = ent[0]
      text = ent[1]
    else
      @errno = errno
      text = errno.is_a?(Integer) ? (ERRNO_TABLE.values.find { |n, _| n == errno } || [nil, "Unknown error #{errno}"])[1] : "unknown error"
    end
    @__msg = msg.nil? ? text : "#{text} - #{msg}"
    super(@__msg)
  end

  def errno
    @errno
  end

  def to_s
    @__msg || super
  end

  def message
    to_s
  end

  def __set_message(m)
    @__msg = m
    @__cruby = true
    self
  end
end

module Host
  def self.fs(func, kind, args)
    yield
  rescue SystemCallError => e
    raise e if e.instance_variable_get(:@__cruby)
    detail = case kind
             when :chmod then args[1]
             when :pair then "(#{args[0]}, #{args[1]})"
             when :each then args[0..-1].find { |x| !File.exist?(x.to_s) } || args[0]
             else args[0]
             end
    detail = detail.to_path if detail.__native_respond_to?(:to_path)
    func = "io_fread" if e.is_a?(Errno::EISDIR)
    raise e.class.new.__set_message("#{e.class.new.message} @ #{func} - #{detail}")
  end

  def self.wrap(owner, names, func, kind = :first)
    names.each do |n|
      next unless owner.method_defined?(n)
      old = :"__orig_#{n}"
      owner.send(:alias_method, old, n)
      owner.send(:define_method, n) do |*a, **kw, &b|
        Host.fs(func, kind, a) { kw.empty? ? __send__(old, *a, &b) : __send__(old, *a, **kw, &b) }
      end
    end
  end
end

Host.wrap(File.singleton_class, [:open, :new, :read, :binread, :readlines, :foreach, :write, :binwrite], "rb_sysopen")
Host.wrap(IO.singleton_class, [:read, :binread, :foreach, :readlines, :write, :binwrite], "rb_sysopen")
Host.wrap(File.singleton_class, [:size], "rb_file_s_size")
Host.wrap(File.singleton_class, [:stat], "rb_file_s_stat")
Host.wrap(File.singleton_class, [:lstat], "rb_file_s_lstat")
Host.wrap(File.singleton_class, [:mtime], "rb_file_s_mtime")
Host.wrap(File.singleton_class, [:atime], "rb_file_s_atime")
Host.wrap(File.singleton_class, [:ctime], "rb_file_s_ctime")
Host.wrap(File.singleton_class, [:delete, :unlink], "apply2files", :each)
Host.wrap(File.singleton_class, [:chmod], "apply2files", :chmod)
Host.wrap(File.singleton_class, [:rename], "rb_file_s_rename", :pair)
Host.wrap(File.singleton_class, [:symlink], "rb_file_s_symlink", :pair)
Host.wrap(File.singleton_class, [:readlink], "rb_readlink")
Host.wrap(File.singleton_class, [:realpath], "rb_check_realpath_internal")
Host.wrap(Dir.singleton_class, [:mkdir], "dir_s_mkdir")
Host.wrap(Dir.singleton_class, [:rmdir, :delete, :unlink], "dir_s_rmdir")
Host.wrap(Dir.singleton_class, [:entries, :children, :each_child, :foreach, :open, :new], "dir_initialize")
Host.wrap(Dir.singleton_class, [:chdir], "chdir_path")

# What Go does for the Ruby program (stat, glob, symlinks ...) is relative to its working directory.
class Dir
  class << self
    alias_method :__native_chdir, :chdir

    def chdir(path = nil, &blk)
      path = (path || ENV["HOME"]).to_s
      old = Dir.pwd
      __native_chdir(path)
      Host.rpc("setcwd", Dir.pwd)
      return 0 unless blk
      begin
        blk.call(path)
      ensure
        __native_chdir(old)
        Host.rpc("setcwd", old)
      end
    end
  end
end

# Every method of File, Dir and FileTest that takes a path takes an object with #to_path too
# (Pathname, File).
[File, Dir, FileTest, File::Stat].each do |klass|
  klass.singleton_methods(false).each do |name|
    next if %i[new allocate].include?(name) && klass == File::Stat
    old = :"__path_#{name}"
    next if klass.__native_respond_to?(old, true)
    klass.singleton_class.send(:alias_method, old, name)
    klass.singleton_class.send(:define_method, name) do |*args, **kw, &blk|
      args = args.map { |x| !x.is_a?(String) && !x.is_a?(IO) && x.__native_respond_to?(:to_path) ? x.to_path : x }
      kw.empty? ? __send__(old, *args, &blk) : __send__(old, *args, **kw, &blk)
    end
  end
end

# Ruby is started in the directory of the Vagrantfile.
Dir.chdir(File.dirname(ARGV[0])) if ARGV[0] && !ARGV[0].empty?
Host.rpc("setcwd", Dir.pwd)

# ------------------------------------------------------------------ Corrections found by comparing with Ruby (test/vagrantfile syntax tests)

class Struct
  alias_method :__native_to_h, :to_h

  def to_h(&blk)
    return __native_to_h unless blk
    r = {}
    each_pair do |k, v|
      pair = blk.call(k, v)
      raise TypeError, "wrong element type #{pair.class} (expected array)" unless pair.is_a?(Array)
      raise ArgumentError, "element has wrong array length (expected 2, was #{pair.size})" unless pair.size == 2
      r[pair[0]] = pair[1]
    end
    r
  end
end

class Hash
  alias_method :__native_to_h, :to_h

  def to_h(&blk)
    return __native_to_h unless blk
    r = {}
    each do |k, v|
      pair = blk.call(k, v)
      raise TypeError, "wrong element type #{pair.class} (expected array)" unless pair.is_a?(Array)
      raise ArgumentError, "element has wrong array length (expected 2, was #{pair.size})" unless pair.size == 2
      r[pair[0]] = pair[1]
    end
    r
  end
end

class Array
  alias_method :__native_pop, :pop
  alias_method :__native_shift, :shift

  def pop(*a)
    return __native_pop if a.empty?
    n = a[0]
    raise TypeError, "no implicit conversion of #{n.class} into Integer" unless n.is_a?(Integer)
    raise ArgumentError, "negative array size" if n < 0
    return [] if n == 0
    return slice!(size - n, n) if n < size
    r = dup
    clear
    r
  end

  def shift(*a)
    return __native_shift if a.empty?
    n = a[0]
    raise TypeError, "no implicit conversion of #{n.class} into Integer" unless n.is_a?(Integer)
    raise ArgumentError, "negative array size" if n < 0
    return [] if n == 0
    return slice!(0, n) if n < size
    r = dup
    clear
    r
  end
end

module Enumerable
  alias_method :__native_min_by, :min_by
  alias_method :__native_max_by, :max_by

  def min_by(n = nil, &blk)
    return __native_min_by(&blk) if n.nil?
    return to_enum(:min_by, n) unless blk
    sort_by(&blk).first(n)
  end

  def max_by(n = nil, &blk)
    return __native_max_by(&blk) if n.nil?
    return to_enum(:max_by, n) unless blk
    sort_by(&blk).reverse.first(n)
  end
end

module Kernel
  alias_method :__native_clone, :clone

  def clone(freeze: nil)
    if freeze == false && frozen?
      Host.missing!("clone(freeze: false) of a frozen object")
    end
    c = __native_clone
    c.freeze if freeze == true && !c.frozen?
    c
  end
end

# mruby doesn't know the names of keyword parameters or which of them are required: parameters and
# arity of what has any would be wrong, so Ruby is asked for them.
module Host
  def self.keywords?(params)
    params.any? { |kind, _| kind == :key || kind == :keyreq || kind == :keyrest }
  end
end

[Proc, Method, UnboundMethod].each do |klass|
  next unless klass.method_defined?(:parameters)
  klass.class_eval do
    alias_method :__native_parameters, :parameters
    alias_method :__native_arity, :arity

    def parameters(*a)
      r = __native_parameters(*a)
      Host.missing!("#{self.class}#parameters of a method with keyword arguments") if Host.keywords?(r)
      r
    end

    def arity
      Host.missing!("#{self.class}#arity of a method with keyword arguments") if Host.keywords?(__native_parameters)
      __native_arity
    end
  end
end

class Range
  alias_method :__native_to_a, :to_a
  alias_method :__native_sum, :sum
  alias_method :__native_inspect, :inspect

  # (1..3.5): the elements are the integers up to 3.5
  def to_a
    if self.begin.is_a?(Integer) && self.end.is_a?(Float)
      r = []
      each { |x| r << x }
      r
    else
      __native_to_a
    end
  end
  alias entries to_a

  def sum(*a, &blk)
    if self.begin.is_a?(Integer) && self.end.is_a?(Float)
      to_a.sum(*a, &blk)
    else
      __native_sum(*a, &blk)
    end
  end

  def inspect
    return "nil#{exclude_end? ? "..." : ".."}nil" if self.begin.nil? && self.end.nil?
    __native_inspect
  end
end

class Regexp
  alias_method :__native_inspect, :inspect

  # a / in the source is written \/ (the source itself has it as it is)
  def inspect
    src = source
    return __native_inspect unless src.include?("/")
    esc = src.gsub(/\\.|\//) { |m| m == "/" ? "\\/" : m }
    o = options
    "/#{esc}/#{o & 4 != 0 ? "m" : ""}#{o & 1 != 0 ? "i" : ""}#{o & 2 != 0 ? "x" : ""}"
  end

  alias_method :__native_to_s, :to_s

  def to_s
    t = __native_to_s
    t.include?("/") ? t.gsub(/\\.|\//) { |m| m == "/" ? "\\/" : m } : t
  end
end

# Errno::EACCES::Errno is 13 and SystemCallError.new(2) is an Errno::ENOENT, as in Ruby.
class SystemCallError
  ERRNO_TABLE.each do |name, (num, _)|
    next unless Errno.constants.include?(name.to_sym)
    k = Errno.const_get(name)
    k.send(:remove_const, :Errno) if k.__native_const_defined?(:Errno, false)
    k.const_set(:Errno, num)
  end

  class << self
    alias_method :__native_new, :new

    def new(msg = nil, errno = nil, *rest)
      if equal?(SystemCallError)
        if msg.is_a?(Integer) && errno.nil?
          errno = msg
          msg = nil
        end
        if errno.is_a?(Integer) && (ent = ERRNO_TABLE.find { |_, (n, _)| n == errno }) && Errno.constants.include?(ent[0].to_sym)
          return Errno.const_get(ent[0]).__native_new(msg)
        end
      end
      __native_new(msg, errno, *rest)
    end
  end
end
