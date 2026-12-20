require "stringio"
module Open3
  class << self
    def __opts(opts)
      [opts[:stdin_data], opts[:chdir]]
    end

    def capture2(*cmd, stdin_data: nil, binmode: false, chdir: nil, **opts)
      env = cmd.first.is_a?(Hash) ? cmd.shift : nil
      c = cmd.size == 1 ? cmd[0].to_s : cmd
      st, out, = Kernel.__run("capture", c, env, stdin_data: stdin_data, chdir: chdir)
      [out, st]
    end

    def capture2e(*cmd, stdin_data: nil, binmode: false, chdir: nil, **opts)
      env = cmd.first.is_a?(Hash) ? cmd.shift : nil
      c = cmd.size == 1 ? cmd[0].to_s : cmd
      st, out, = Kernel.__run("capture", c, env, stdin_data: stdin_data, chdir: chdir, err_to_out: true)
      [out, st]
    end

    def capture3(*cmd, stdin_data: nil, binmode: false, chdir: nil, **opts)
      env = cmd.first.is_a?(Hash) ? cmd.shift : nil
      c = cmd.size == 1 ? cmd[0].to_s : cmd
      st, out, err = Kernel.__run("capture", c, env, stdin_data: stdin_data, chdir: chdir)
      [out, err, st]
    end

    # popen3 and friends run the command to the end first: the block gets the streams to read.
    def popen3(*cmd, **opts)
      out, err, st = capture3(*cmd, **opts)
      w = StringIO.new
      thr = Struct.new(:value, :pid).new(st, st.pid)
      def thr.join(*); self; end
      res = [w, StringIO.new(out), StringIO.new(err), thr]
      block_given? ? yield(*res) : res
    end

    def popen2(*cmd, **opts)
      out, st = capture2(*cmd, **opts)
      thr = Struct.new(:value, :pid).new(st, st.pid)
      def thr.join(*); self; end
      res = [StringIO.new, StringIO.new(out), thr]
      block_given? ? yield(*res) : res
    end

    def popen2e(*cmd, **opts)
      out, st = capture2e(*cmd, **opts)
      thr = Struct.new(:value, :pid).new(st, st.pid)
      def thr.join(*); self; end
      res = [StringIO.new, StringIO.new(out), thr]
      block_given? ? yield(*res) : res
    end
  end
end
