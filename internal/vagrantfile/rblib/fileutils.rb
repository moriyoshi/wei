module FileUtils
  VERSION = "1.7.3"

  class << self
    def __list(x)
      x.is_a?(Array) ? x.flatten.map { |f| f.__native_respond_to?(:to_path) ? f.to_path : f.to_s } : [x.__native_respond_to?(:to_path) ? x.to_path : x.to_s]
    end

    def __say(verbose, msg)
      $stderr.puts(msg) if verbose
    end

    def pwd
      Dir.pwd
    end
    alias getwd pwd

    def cd(dir, verbose: false, &blk)
      __say(verbose, "cd #{dir}")
      Dir.chdir(dir, &blk)
    end
    alias chdir cd

    def mkdir(list, mode: nil, noop: false, verbose: false)
      __say(verbose, "mkdir #{__list(list).join(" ")}")
      return if noop
      __list(list).each { |d| Dir.mkdir(d) }
      __list(list)
    end

    def mkdir_p(list, mode: nil, noop: false, verbose: false)
      __say(verbose, "mkdir -p #{__list(list).join(" ")}")
      return __list(list) if noop
      __list(list).each do |d|
        d = d.chomp("/") unless d == "/"
        next if File.directory?(d)
        parts = d.split("/")
        cur = d.start_with?("/") ? "" : nil
        parts.each do |seg|
          next if seg.empty?
          cur = cur.nil? ? seg : cur + "/" + seg
          next if File.directory?(cur)
          Dir.mkdir(cur)
        end
      end
      __list(list)
    end
    alias makedirs mkdir_p
    alias mkpath mkdir_p

    def rmdir(list, parents: false, noop: false, verbose: false)
      __say(verbose, "rmdir #{__list(list).join(" ")}")
      return if noop
      __list(list).each { |d| Dir.rmdir(d) }
      __list(list)
    end

    def rm(list, force: false, noop: false, verbose: false)
      __say(verbose, "rm#{force ? " -f" : ""} #{__list(list).join(" ")}")
      return if noop
      __list(list).each do |f|
        begin
          File.delete(f)
        rescue SystemCallError
          raise unless force
        end
      end
      __list(list)
    end
    alias remove rm

    def rm_f(list, noop: false, verbose: false)
      rm(list, force: true, noop: noop, verbose: verbose)
    end
    alias safe_unlink rm_f

    def rm_r(list, force: false, noop: false, verbose: false, secure: false)
      __say(verbose, "rm -r#{force ? "f" : ""} #{__list(list).join(" ")}")
      return if noop
      __list(list).each do |f|
        begin
          __rm_r(f)
        rescue SystemCallError
          raise unless force
        end
      end
      __list(list)
    end

    def __rm_r(f)
      if File.symlink?(f) || !File.directory?(f)
        File.delete(f)
      else
        Dir.children(f).each { |c| __rm_r(File.join(f, c)) }
        Dir.rmdir(f)
      end
    end

    def rm_rf(list, noop: false, verbose: false, secure: false)
      rm_r(list, force: true, noop: noop, verbose: verbose)
    end
    alias rmtree rm_rf
    alias remove_dir rm_rf
    alias remove_entry_secure rm_rf
    alias remove_entry rm_rf

    def touch(list, noop: false, verbose: false, mtime: nil, nocreate: false)
      __say(verbose, "touch #{nocreate ? "-c " : ""}#{__list(list).join(" ")}")
      return if noop
      __list(list).each do |f|
        if File.exist?(f)
          File.utime(mtime, mtime, f)
        elsif !nocreate
          File.open(f, "a") { }
        end
      end
      __list(list)
    end

    def cp(src, dest, preserve: false, noop: false, verbose: false)
      __say(verbose, "cp #{preserve ? "-p " : ""}#{__list(src).join(" ")} #{dest}")
      return if noop
      __list(src).each do |s|
        d = File.directory?(dest.to_s) ? File.join(dest.to_s, File.basename(s)) : dest.to_s
        File.binwrite(d, File.binread(s))
        File.chmod(File.stat(s).mode & 07777, d) if preserve
      end
      nil
    end
    alias copy cp

    def cp_r(src, dest, preserve: false, noop: false, verbose: false, dereference_root: true, remove_destination: false)
      __say(verbose, "cp -r#{preserve ? "p" : ""} #{__list(src).join(" ")} #{dest}")
      return if noop
      __list(src).each do |s|
        d = File.directory?(dest.to_s) ? File.join(dest.to_s, File.basename(s)) : dest.to_s
        __cp_r(s, d, preserve)
      end
      nil
    end

    def __cp_r(s, d, preserve)
      if File.symlink?(s)
        File.symlink(File.readlink(s), d)
      elsif File.directory?(s)
        Dir.mkdir(d) unless File.directory?(d)
        Dir.children(s).sort.each { |c| __cp_r(File.join(s, c), File.join(d, c), preserve) }
      else
        File.binwrite(d, File.binread(s))
        File.chmod(File.stat(s).mode & 07777, d) if preserve
      end
    end

    def copy_entry(src, dest, preserve = false, dereference_root = false, remove_destination = false)
      __cp_r(src.to_s, dest.to_s, preserve)
    end

    def mv(src, dest, force: nil, noop: false, verbose: false, secure: false)
      __say(verbose, "mv #{force ? "-f " : ""}#{__list(src).join(" ")} #{dest}")
      return 0 if noop
      __list(src).each do |s|
        d = File.directory?(dest.to_s) ? File.join(dest.to_s, File.basename(s)) : dest.to_s
        File.rename(s, d)
      end
      0
    end
    alias move mv

    def ln_s(src, dest, force: nil, relative: false, target_directory: true, noop: false, verbose: false)
      __say(verbose, "ln -s#{force ? "f" : ""} #{__list(src).join(" ")} #{dest}")
      return 0 if noop
      __list(src).each do |s|
        d = File.directory?(dest.to_s) ? File.join(dest.to_s, File.basename(s)) : dest.to_s
        File.delete(d) if force && (File.exist?(d) || File.symlink?(d))
        File.symlink(s, d)
      end
      0
    end
    alias symlink ln_s

    def ln_sf(src, dest, noop: false, verbose: false)
      ln_s(src, dest, force: true, noop: noop, verbose: verbose)
    end

    def ln(src, dest, force: nil, noop: false, verbose: false)
      Host.missing!("FileUtils.ln")
    end
    alias link ln

    def chmod(mode, list, noop: false, verbose: false)
      __say(verbose, "chmod #{mode.is_a?(Integer) ? format("%04o", mode) : mode} #{__list(list).join(" ")}")
      return if noop
      Host.missing!("FileUtils.chmod with a symbolic mode") unless mode.is_a?(Integer)
      __list(list).each { |f| File.chmod(mode, f) }
    end

    def chmod_R(mode, list, noop: false, verbose: false, force: false)
      Host.missing!("FileUtils.chmod_R") unless mode.is_a?(Integer)
      __list(list).each do |f|
        File.chmod(mode, f)
        Dir.children(f).each { |c| chmod_R(mode, File.join(f, c)) } if File.directory?(f) && !File.symlink?(f)
      end
    end

    def chown(*)
      Host.missing!("FileUtils.chown")
    end
    alias chown_R chown

    def compare_file(a, b)
      File.binread(a) == File.binread(b)
    end
    alias identical? compare_file
    alias cmp compare_file

    def install(src, dest, mode: nil, owner: nil, group: nil, preserve: false, noop: false, verbose: false)
      cp(src, dest, preserve: preserve, noop: noop, verbose: verbose)
      chmod(mode, dest) if mode && !noop
    end

    def uptodate?(new, old_list)
      return false unless File.exist?(new)
      t = File.mtime(new)
      old_list.all? { |o| !File.exist?(o) || File.mtime(o) < t }
    end
  end

  module Verbose; end
  module NoWrite; end
  module DryRun; end

  class << self
    FileUtils.singleton_methods(false).each do |m|
      next if m.to_s.start_with?("__")
    end
  end

  # Instance methods, for `include FileUtils`
  [:pwd, :getwd, :cd, :chdir, :mkdir, :mkdir_p, :makedirs, :mkpath, :rmdir, :rm, :remove, :rm_f, :safe_unlink, :rm_r, :rm_rf,
   :rmtree, :remove_dir, :remove_entry, :remove_entry_secure, :touch, :cp, :copy, :cp_r, :copy_entry, :mv, :move, :ln_s, :symlink,
   :ln_sf, :ln, :link, :chmod, :chmod_R, :chown, :chown_R, :compare_file, :identical?, :cmp, :install, :uptodate?].each do |m|
    define_method(m) { |*a, **kw, &b| FileUtils.__send__(m, *a, **kw, &b) }
  end
end
