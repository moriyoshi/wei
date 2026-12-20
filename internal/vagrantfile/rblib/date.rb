require "time"

class Date
  include Comparable
  MONTHNAMES = [nil, "January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"]
  ABBR_MONTHNAMES = [nil] + MONTHNAMES[1..-1].map { |m| m[0, 3] }
  DAYNAMES = %w[Sunday Monday Tuesday Wednesday Thursday Friday Saturday]
  ABBR_DAYNAMES = DAYNAMES.map { |d| d[0, 3] }
  ITALY = 2299161
  GREGORIAN = -Float::INFINITY
  class Error < ArgumentError; end

  def self.leap?(y)
    (y % 4 == 0 && y % 100 != 0) || y % 400 == 0
  end
  class << self
    alias gregorian_leap? leap?
  end

  def self.days_in_month(y, m)
    [nil, 31, leap?(y) ? 29 : 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31][m]
  end

  def self.valid_date?(y, m, d, start = nil)
    return false unless y.is_a?(Integer) && m.is_a?(Integer) && d.is_a?(Integer)
    m += 13 if m < 0
    return false if m < 1 || m > 12
    dim = days_in_month(y, m)
    d = dim + d + 1 if d < 0
    d >= 1 && d <= dim
  end
  class << self
    alias valid_civil? valid_date?
  end

  # days since 1970-01-01
  def self.__civil_to_days(y, m, d)
    y -= 1 if m <= 2
    era = (y >= 0 ? y : y - 399) / 400
    yoe = y - era * 400
    doy = (153 * (m + (m > 2 ? -3 : 9)) + 2) / 5 + d - 1
    doe = yoe * 365 + yoe / 4 - yoe / 100 + doy
    era * 146097 + doe - 719468
  end

  def self.__days_to_civil(z)
    z += 719468
    era = (z >= 0 ? z : z - 146096) / 146097
    doe = z - era * 146097
    yoe = (doe - doe / 1460 + doe / 36524 - doe / 146096) / 365
    y = yoe + era * 400
    doy = doe - (365 * yoe + yoe / 4 - yoe / 100)
    mp = (5 * doy + 2) / 153
    d = doy - (153 * mp + 2) / 5 + 1
    m = mp + (mp < 10 ? 3 : -9)
    y += 1 if m <= 2
    [y, m, d]
  end

  def self.today
    t = Time.now
    new(t.year, t.month, t.day)
  end

  def self.civil(*a)
    new(*a)
  end

  def self.jd(jd = 0, start = nil)
    d = allocate
    d.__init_days(jd - 2440588)
    d
  end

  def self.parse(str, comp = true, start = nil)
    s = str.to_s
    if (m = s.match(/(\d{4})-(\d{1,2})-(\d{1,2})/))
      new(m[1].to_i, m[2].to_i, m[3].to_i)
    elsif (m = s.match(/\A(\d{4})(\d{2})(\d{2})\z/))
      new(m[1].to_i, m[2].to_i, m[3].to_i)
    elsif (m = s.match(/(\d{1,2})\/(\d{1,2})\/(\d{4})/))
      Host.missing!("Date.parse of #{s.inspect}")
    else
      raise Date::Error, "invalid date"
    end
  end

  def self.iso8601(str, start = nil)
    raise Date::Error, "invalid date" unless str.to_s =~ /\A\d{4}-\d{2}-\d{2}\z/
    parse(str)
  end

  def self.strptime(str, fmt = "%F", start = nil)
    raise Date::Error, "invalid date" unless fmt == "%F" && str.to_s =~ /\A\d{4}-\d{1,2}-\d{1,2}\z/
    parse(str)
  end

  def initialize(y = -4712, m = 1, d = 1, start = nil)
    m += 13 if m < 0
    raise Date::Error, "invalid date" unless Date.valid_date?(y, m, d)
    d = Date.days_in_month(y, m) + d + 1 if d < 0
    @days = Date.__civil_to_days(y, m, d)
    @y, @m, @d = y, m, d
  end

  def __init_days(days)
    @days = days
    @y, @m, @d = Date.__days_to_civil(days)
  end

  attr_reader :year, :month, :day
  def year; @y; end
  def month; @m; end
  alias mon month
  def day; @d; end
  alias mday day

  def jd
    @days + 2440588
  end

  def wday
    (@days + 4) % 7
  end

  def yday
    @days - Date.__civil_to_days(@y, 1, 1) + 1
  end

  def cwday
    wday == 0 ? 7 : wday
  end

  def cweek
    Host.missing!("Date#cweek")
  end

  def leap?
    Date.leap?(@y)
  end

  def +(n)
    raise TypeError, "expected numeric" unless n.is_a?(Numeric)
    d = Date.allocate
    d.__init_days(@days + n.floor)
    d
  end

  def -(o)
    if o.is_a?(Date)
      Rational(@days - o.__days, 1)
    else
      self + (-o)
    end
  end

  def __days
    @days
  end

  def >>(n)
    y = @y + (@m - 1 + n).div(12)
    m = (@m - 1 + n) % 12 + 1
    d = [@d, Date.days_in_month(y, m)].min
    Date.new(y, m, d)
  end

  def <<(n)
    self >> -n
  end

  def next_day(n = 1); self + n; end
  def prev_day(n = 1); self - n; end
  def next_month(n = 1); self >> n; end
  def prev_month(n = 1); self << n; end
  def next_year(n = 1); self >> (n * 12); end
  def prev_year(n = 1); self << (n * 12); end
  def next; next_day; end
  alias succ next

  def <=>(o)
    return @days <=> o.__days if o.is_a?(Date)
    nil
  end

  def ==(o)
    o.is_a?(Date) && @days == o.__days
  end
  alias eql? ==

  def hash
    @days.hash
  end

  def ===(o)
    o.is_a?(Date) && @days == o.__days
  end

  def step(limit, by = 1)
    return to_enum(:step, limit, by) unless block_given?
    d = self
    if by > 0
      while d <= limit
        yield d
        d += by
      end
    else
      while d >= limit
        yield d
        d += by
      end
    end
    self
  end

  def upto(max, &blk)
    step(max, 1, &blk)
  end

  def downto(min, &blk)
    step(min, -1, &blk)
  end

  def sunday?; wday == 0; end
  def monday?; wday == 1; end
  def tuesday?; wday == 2; end
  def wednesday?; wday == 3; end
  def thursday?; wday == 4; end
  def friday?; wday == 5; end
  def saturday?; wday == 6; end

  def to_time
    Time.local(@y, @m, @d)
  end

  def to_date
    self
  end

  def strftime(fmt = "%F")
    Time.utc(@y, @m, @d).strftime(fmt)
  end

  def to_s
    format("%04d-%02d-%02d", @y, @m, @d)
  end
  alias iso8601 to_s
  alias xmlschema to_s

  def inspect
    "#<Date: #{to_s} ((#{jd}j,0s,0n),+0s,2299161j)>"
  end

  def beginning_of_month
    Date.new(@y, @m, 1)
  end

  def end_of_month
    Date.new(@y, @m, -1)
  end
end

class Time
  def to_date
    Date.new(year, month, day)
  end
end
