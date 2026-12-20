module Etc
  Passwd = Struct.new(:name, :passwd, :uid, :gid, :gecos, :dir, :shell)
  Group = Struct.new(:name, :passwd, :gid, :mem)
  Uname = nil

  class << self
    def getlogin
      ENV["USER"] || ENV["LOGNAME"] || (i = Host.rpc("userinfo")) && i[0]
    end

    def getpwuid(uid = nil)
      i = Host.rpc("userinfo", uid ? uid.to_s : "")
      return nil unless i
      Passwd.new(i[0], "x", i[1], i[2], i[4], i[3], ENV["SHELL"] || "/bin/sh")
    end

    def getpwnam(name)
      i = Host.rpc("userinfo", "") 
      raise ArgumentError, "can't find user for #{name}" unless i && i[0] == name
      getpwuid
    end

    def nprocessors
      Host.rpc("nproc")
    end

    def uname
      s, n, r, v, m = Host.rpc("uname")
      { sysname: s, nodename: n, release: r, version: v, machine: m }
    end

    def sysconfdir
      "/etc"
    end

    def systmpdir
      "/tmp"
    end
  end
end
