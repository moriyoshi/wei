module Timeout
  class Error < RuntimeError
    def self.handle_timeout(message)
      raise self, message
    end
  end
  class ExitException < Exception; end

  # The built-in Ruby can't interrupt a block: it runs it, then reports a block that took too
  # long as a timeout, which is what the caller sees from Ruby when the block does not
  # catch the exception.
  def self.timeout(sec, klass = nil, message = nil)
    return yield(sec) if sec.nil? || sec == 0
    t = Process.clock_gettime(Process::CLOCK_MONOTONIC)
    r = yield(sec)
    if Process.clock_gettime(Process::CLOCK_MONOTONIC) - t > sec
      raise (klass || Error), (message || "execution expired")
    end
    r
  end

  def timeout(*args, &blk)
    Timeout.timeout(*args, &blk)
  end
end
TimeoutError = Timeout::Error unless defined?(TimeoutError)
