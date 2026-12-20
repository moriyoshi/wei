require "securerandom"
require "fileutils"

class Dir
  class << self
    def tmpdir
      ENV["TMPDIR"] || "/tmp"
    end

    def mktmpdir(prefix_suffix = nil, tmpdir = nil, **opts)
      prefix, suffix = prefix_suffix.is_a?(Array) ? prefix_suffix : [prefix_suffix || "d", ""]
      base = tmpdir || Dir.tmpdir
      path = nil
      loop do
        path = File.join(base, "#{prefix}#{Time.now.strftime("%Y%m%d")}-#{Process.pid}-#{SecureRandom.alphanumeric(6).downcase}#{suffix}")
        break unless File.exist?(path)
      end
      Dir.mkdir(path, 0o700)
      return path unless block_given?
      begin
        yield path
      ensure
        FileUtils.rm_rf(path)
      end
    end
  end
end

class Tempfile
  attr_reader :path

  def self.create(basename = "", tmpdir = nil, **opts)
    t = new(basename, tmpdir)
    return t unless block_given?
    begin
      yield t
    ensure
      t.close
      t.unlink
    end
  end

  def self.open(*args, **opts)
    t = new(*args)
    return t unless block_given?
    begin
      yield t
    ensure
      t.close
    end
  end

  def initialize(basename = "", tmpdir = nil, mode: 0, **opts)
    prefix, suffix = basename.is_a?(Array) ? basename : [basename, ""]
    base = tmpdir || Dir.tmpdir
    loop do
      @path = File.join(base, "#{prefix}#{Time.now.strftime("%Y%m%d")}-#{Process.pid}-#{SecureRandom.alphanumeric(6).downcase}#{suffix}")
      break unless File.exist?(@path)
    end
    @file = File.open(@path, "w+")
  end

  def method_missing(name, *args, &blk)
    if @file.__native_respond_to?(name)
      @file.__send__(name, *args, &blk)
    else
      super
    end
  end

  def respond_to_missing?(name, priv = false)
    @file.__native_respond_to?(name, priv) || super
  end

  def close(unlink_now = false)
    @file.close unless @file.closed?
    unlink if unlink_now
    nil
  end

  def close!
    close(true)
  end

  def open
    @file.close unless @file.closed?
    @file = File.open(@path, "r+")
    self
  end

  def unlink
    File.delete(@path) if File.exist?(@path)
    true
  end
  alias delete unlink

  def size
    @file.closed? ? File.size(@path) : (@file.flush; File.size(@path))
  end
  alias length size
end
