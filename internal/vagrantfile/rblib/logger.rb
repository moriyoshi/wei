class Logger
  module Severity
    DEBUG = 0
    INFO = 1
    WARN = 2
    ERROR = 3
    FATAL = 4
    UNKNOWN = 5
  end
  include Severity

  SEV_LABEL = %w[DEBUG INFO WARN ERROR FATAL ANY]

  class Formatter
    Format = "%s, [%s #%d] %5s -- %s: %s\n"
    attr_accessor :datetime_format

    def call(severity, time, progname, msg)
      Format % [severity[0], (@datetime_format ? time.strftime(@datetime_format) : time.strftime("%Y-%m-%dT%H:%M:%S.%6N")), Process.pid, severity, progname, msg2str(msg)]
    end

    def msg2str(msg)
      case msg
      when String then msg
      when Exception then "#{msg.message} (#{msg.class})\n#{(msg.backtrace || []).join("\n")}"
      else msg.inspect
      end
    end
  end

  attr_accessor :level, :progname, :formatter, :datetime_format

  def initialize(logdev = nil, shift_age = 0, shift_size = 1048576, level: DEBUG, progname: nil, formatter: nil, datetime_format: nil)
    @logdev = logdev.is_a?(String) ? File.open(logdev, "a") : logdev
    @level = level.is_a?(Integer) ? level : SEV_LABEL.index(level.to_s.upcase) || 0
    @progname = progname
    @formatter = formatter
    @default_formatter = Formatter.new
    self.datetime_format = datetime_format
  end

  def datetime_format=(f)
    @default_formatter.datetime_format = f
    @datetime_format = f
  end

  def level=(l)
    @level = l.is_a?(Integer) ? l : SEV_LABEL.index(l.to_s.upcase) || 0
  end

  def add(severity, message = nil, progname = nil)
    severity ||= UNKNOWN
    return true if @logdev.nil? || severity < @level
    progname ||= @progname
    if message.nil?
      if block_given?
        message = yield
      else
        message = progname
        progname = @progname
      end
    end
    @logdev.write((@formatter || @default_formatter).call(SEV_LABEL[severity] || "ANY", Time.now, progname, message))
    true
  end
  alias log add

  def <<(msg)
    @logdev && @logdev.write(msg)
    self
  end

  %w[debug info warn error fatal unknown].each_with_index do |name, i|
    define_method(name) { |progname = nil, &blk| add(i, nil, progname, &blk) }
    define_method("#{name}?") { @level <= i }
    define_method("#{name}!") { @level = i }
  end

  def close
    @logdev.close if @logdev.__native_respond_to?(:close) && @logdev != $stdout && @logdev != $stderr
  end
end
