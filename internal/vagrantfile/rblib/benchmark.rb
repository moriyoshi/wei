module Benchmark
  class Tms
    attr_reader :utime, :stime, :cutime, :cstime, :real, :total, :label

    def initialize(utime = 0.0, stime = 0.0, cutime = 0.0, cstime = 0.0, real = 0.0, label = nil)
      @utime, @stime, @cutime, @cstime, @real, @label = utime, stime, cutime, cstime, real, label.to_s
      @total = utime + stime + cutime + cstime
    end

    def format(fmt = nil)
      "%10.6f %10.6f %10.6f (%10.6f)\n" % [utime, stime, total, real]
    end
    alias to_s format
  end

  CAPTION = "      user     system      total        real\n"

  def self.realtime
    t = Process.clock_gettime(Process::CLOCK_MONOTONIC)
    yield
    Process.clock_gettime(Process::CLOCK_MONOTONIC) - t
  end

  def self.measure(label = "")
    t0 = Process.clock_gettime(Process::CLOCK_MONOTONIC)
    yield
    t1 = Process.clock_gettime(Process::CLOCK_MONOTONIC)
    Tms.new(t1 - t0, 0.0, 0.0, 0.0, t1 - t0, label)
  end

  def self.bm(label_width = 0)
    puts " " * label_width + CAPTION
    r = Report.new(label_width)
    yield r
    r.list
  end

  class Report
    attr_reader :list

    def initialize(w)
      @w = w
      @list = []
    end

    def report(label = "", &blk)
      print label.to_s.ljust(@w)
      t = Benchmark.measure(label, &blk)
      print t.format
      @list << t
      t
    end
    alias item report
  end
end
