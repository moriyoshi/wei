class Pathname
  include Comparable

  SEPARATOR_PAT = /\//
  SEPARATOR_LIST = "/"

  def initialize(path)
    path = path.to_path if path.__native_respond_to?(:to_path)
    raise TypeError, "no implicit conversion of #{path.class} into String" unless path.is_a?(String)
    raise ArgumentError, "pathname contains null byte" if path.include?("\0")
    @path = path.dup
  end

  def self.pwd
    new(Dir.pwd)
  end

  def self.getwd
    pwd
  end

  def self.glob(*args, **kw, &blk)
    r = Dir.glob(*args, **kw).map { |f| new(f) }
    return r.each(&blk) && nil if blk
    r
  end

  def to_s
    @path.dup
  end
  alias to_path to_s

  def inspect
    "#<Pathname:#{@path}>"
  end

  def ==(other)
    other.is_a?(Pathname) && @path == other.to_s
  end
  alias === ==
  alias eql? ==

  def <=>(other)
    return nil unless other.is_a?(Pathname)
    @path.tr("/", "\0") <=> other.to_s.tr("/", "\0")
  end

  def hash
    @path.hash
  end

  def freeze
    super
    @path.freeze
    self
  end

  def +(other)
    other = Pathname.new(other) unless other.is_a?(Pathname)
    Pathname.new(plus(@path, other.to_s))
  end
  alias / +

  def plus(base, rel)
    return rel if rel.start_with?("/")
    segs = rel.split("/").reject { |x| x.empty? || x == "." }
    while segs.first == ".."
      b = File.basename(base)
      break if b == ".." || base == "." || base.empty?
      if base == "/" || b == "/"
        segs.shift
        next
      end
      base = File.dirname(base)
      segs.shift
    end
    return base if segs.empty?
    return segs.join("/") if base == "."
    base == "/" ? "/" + segs.join("/") : base.chomp("/") + "/" + segs.join("/")
  end
  private :plus

  def join(*args)
    return self if args.empty?
    result = args.pop
    result = Pathname.new(result) unless result.is_a?(Pathname)
    return result if result.absolute?
    args.reverse_each do |arg|
      arg = Pathname.new(arg) unless arg.is_a?(Pathname)
      result = arg + result
      return result if result.absolute?
    end
    self + result
  end

  def absolute?
    @path.start_with?("/")
  end

  def relative?
    !absolute?
  end

  def root?
    @path =~ /\A\/+\z/ ? true : false
  end

  def basename(*a)
    Pathname.new(File.basename(@path, *a))
  end

  def dirname
    Pathname.new(File.dirname(@path))
  end

  def parent
    self + ".."
  end

  def extname
    File.extname(@path)
  end

  def sub_ext(repl)
    ext = File.extname(@path)
    Pathname.new(@path.chomp(ext) + repl)
  end

  def sub(*args, &blk)
    Pathname.new(blk ? @path.sub(*args, &blk) : @path.sub(*args))
  end

  def split
    File.split(@path).map { |f| Pathname.new(f) }
  end

  def expand_path(*a)
    Pathname.new(File.expand_path(@path, *a))
  end

  def realpath(*a)
    Pathname.new(File.realpath(@path, *a))
  end

  def realdirpath(*a)
    Pathname.new(File.realdirpath(@path, *a))
  end

  def cleanpath(consider_symlink = false)
    path = @path
    return Pathname.new(".") if path.empty?
    abs = path.start_with?("/")
    parts = []
    path.split("/").each do |seg|
      next if seg.empty? || seg == "."
      if seg == ".."
        if parts.empty? || parts.last == ".."
          parts << ".." unless abs
        else
          parts.pop
        end
      else
        parts << seg
      end
    end
    r = parts.join("/")
    r = "/" + r if abs
    r = "." if r.empty?
    Pathname.new(r)
  end

  def each_filename(&blk)
    return to_enum(:each_filename) unless blk
    @path.split("/").reject(&:empty?).each(&blk)
    nil
  end

  def descend
    return to_enum(:descend) unless block_given?
    vs = []
    ascend { |v| vs << v }
    vs.reverse_each { |v| yield v }
    nil
  end

  def ascend
    return to_enum(:ascend) unless block_given?
    path = @path
    yield self
    while (r = File.dirname(path)) != path && r != "."
      path = r
      yield Pathname.new(path)
    end
    nil
  end

  def relative_path_from(base_directory)
    base = base_directory.is_a?(Pathname) ? base_directory : Pathname.new(base_directory)
    dest = cleanpath.to_s.split("/").reject(&:empty?)
    from = base.cleanpath.to_s.split("/").reject(&:empty?)
    raise ArgumentError, "different prefix: #{@path.inspect} and #{base.to_s.inspect}" if absolute? != base.absolute?
    dest.shift if dest.first == "." && false
    while !dest.empty? && !from.empty? && dest.first == from.first
      dest.shift
      from.shift
    end
    raise ArgumentError, "base_directory has ..: #{base.to_s.inspect}" if from.include?("..")
    r = ([".."] * from.size) + dest
    Pathname.new(r.empty? ? "." : r.join("/"))
  end

  def children(with_directory = true)
    Dir.children(@path).sort.map { |e| with_directory ? self + e : Pathname.new(e) }
  end

  def each_child(with_directory = true, &blk)
    children(with_directory).each(&blk)
  end

  def entries
    Dir.entries(@path).map { |e| Pathname.new(e) }
  end

  def each_entry(&blk)
    Dir.foreach(@path) { |f| yield Pathname.new(f) }
  end

  def glob(pattern, flags = 0, &blk)
    r = Dir.glob(pattern, flags, base: @path).map { |f| self + f }
    return r.each(&blk) && nil if blk
    r
  end

  def exist?; File.exist?(@path); end
  def file?; File.file?(@path); end
  def directory?; File.directory?(@path); end
  def symlink?; File.symlink?(@path); end
  def readable?; File.readable?(@path); end
  def writable?; File.writable?(@path); end
  def executable?; File.executable?(@path); end
  def zero?; File.zero?(@path); end
  def empty?; directory? ? Dir.empty?(@path) : File.empty?(@path); end
  def size; File.size(@path); end
  def mtime; File.mtime(@path); end
  def atime; File.atime(@path); end
  def ctime; File.ctime(@path); end
  def stat; File.stat(@path); end
  def lstat; File.lstat(@path); end
  def ftype; File.ftype(@path); end
  def readlink; Pathname.new(File.readlink(@path)); end
  def read(*a); File.read(@path, *a); end
  def binread(*a); File.binread(@path, *a); end
  def readlines(*a, **kw); File.readlines(@path, *a, **kw); end
  def each_line(*a, &blk); File.foreach(@path, *a, &blk); end
  def write(*a); File.write(@path, *a); end
  def binwrite(*a); File.binwrite(@path, *a); end
  def open(*a, &blk); File.open(@path, *a, &blk); end
  def delete; directory? ? Dir.rmdir(@path) : File.delete(@path); end
  alias unlink delete
  def rename(to); File.rename(@path, to.to_s); end
  def chmod(mode); File.chmod(mode, @path); end
  def mkdir(*a); Dir.mkdir(@path, *a); end
  def rmdir; Dir.rmdir(@path); end

  def mkpath(mode: nil)
    require "fileutils"
    FileUtils.mkdir_p(@path)
    self
  end

  def rmtree(**kw)
    require "fileutils"
    FileUtils.rm_rf(@path)
    self
  end

  def find(&blk)
    require "find"
    Find.find(@path) { |f| yield Pathname.new(f) }
  end

  def fnmatch(pattern, *a)
    File.fnmatch(pattern, @path, *a)
  end
  alias fnmatch? fnmatch
end

module Kernel
  def Pathname(path)
    return path if Pathname === path
    Pathname.new(path)
  end
  module_function :Pathname
end
