class Monitor
  def initialize
    @count = 0
  end

  def enter
    @count += 1
    nil
  end
  alias mon_enter enter

  def exit
    raise ThreadError, "current thread not owner" if @count == 0
    @count -= 1
    nil
  end
  alias mon_exit exit

  def try_enter
    enter
    true
  end
  alias mon_try_enter try_enter

  def synchronize
    enter
    begin
      yield
    ensure
      self.exit
    end
  end
  alias mon_synchronize synchronize

  def mon_locked?
    @count > 0
  end

  def mon_owned?
    @count > 0
  end

  def new_cond
    Host.missing!("Monitor#new_cond")
  end
end

module MonitorMixin
  def mon_initialize
    @mon_data = Monitor.new
  end

  def mon_enter
    (@mon_data ||= Monitor.new).enter
  end

  def mon_exit
    @mon_data.exit
  end

  def mon_synchronize(&blk)
    (@mon_data ||= Monitor.new).synchronize(&blk)
  end
  alias synchronize mon_synchronize
end
