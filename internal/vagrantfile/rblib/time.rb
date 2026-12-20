# require "time": Time.parse, Time.strptime and the formats of Time.

class Time
  ZONES = {
    "UTC" => 0, "GMT" => 0, "Z" => 0, "UT" => 0,
    "EST" => -5 * 3600, "EDT" => -4 * 3600, "CST" => -6 * 3600, "CDT" => -5 * 3600,
    "MST" => -7 * 3600, "MDT" => -6 * 3600, "PST" => -8 * 3600, "PDT" => -7 * 3600,
    "JST" => 9 * 3600
  }.freeze
  MONTH_ABBR = %w[jan feb mar apr may jun jul aug sep oct nov dec].freeze

  class << self
    # The place of a zone as the argument of Time.new: "UTC" for a name of UTC, else "+hh:mm"
    def __zone_arg(z)
      return nil if z.nil? || z.empty?
      u = z.upcase
      return "UTC" if u == "UTC" || u == "GMT" || u == "Z" || u == "UT"
      if ZONES.key?(u)
        off = ZONES[u]
        return format("%s%02d:%02d", off < 0 ? "-" : "+", off.abs / 3600, off.abs % 3600 / 60)
      end
      if (m = /\A([-+])(\d\d)(?::?(\d\d))?\z/.match(z))
        return "#{m[1]}#{m[2]}:#{m[3] || '00'}"
      end
      Host.missing!("Time.parse of the time zone #{z}")
    end

    def __build(y, mo, d, h, mi, s, frac_ns, zone, now)
      zone = __zone_arg(zone)
      y ||= now.year
      mo ||= (y == now.year && false) ? now.month : (mo || 1)
      t = Time.new(y, mo, d || 1, h || 0, mi || 0, s || 0, zone)
      frac_ns && frac_ns > 0 ? t + Rational(frac_ns, 1_000_000_000) : t
    end

    def parse(str, now = nil)
      raise TypeError, "no implicit conversion of #{str.nil? ? 'nil' : str.class} into String" unless str.__native_respond_to?(:to_str)
      now ||= Time.now
      s = str.to_str.strip
      raise ArgumentError, "no time information in #{str.inspect}" if s.empty?
      zre = '(Z|UTC|GMT|UT|[A-Z]{3}|[-+]\d\d(?::?\d\d)?)'
      if (m = /\A(\d{4})[-\/](\d{1,2})[-\/](\d{1,2})(?:[T\s]+(\d{1,2}):(\d{2})(?::(\d{2})(?:[.,](\d+))?)?)?\s*#{zre}?\z/i.match(s))
        return __build(m[1].to_i, m[2].to_i, m[3].to_i, m[4] && m[4].to_i, m[5] && m[5].to_i, m[6] && m[6].to_i,
                       m[7] && (m[7] + "000000000")[0, 9].to_i, m[8], now)
      end
      if (m = /\A(?:[A-Za-z]{3,9},?\s+)?(\d{1,2})\s+([A-Za-z]{3,9})\.?,?\s+(\d{4})(?:\s+(\d{1,2}):(\d{2})(?::(\d{2}))?)?\s*#{zre}?\z/.match(s)) &&
         (mo = MONTH_ABBR.index(m[2][0, 3].downcase))
        return __build(m[3].to_i, mo + 1, m[1].to_i, m[4] && m[4].to_i, m[5] && m[5].to_i, m[6] && m[6].to_i, nil, m[7], now)
      end
      if (m = /\A(?:[A-Za-z]{3,9},?\s+)?([A-Za-z]{3,9})\.?\s+(\d{1,2})(?:st|nd|rd|th)?,?\s+(\d{4})(?:\s+(\d{1,2}):(\d{2})(?::(\d{2}))?)?\s*#{zre}?\z/.match(s)) &&
         (mo = MONTH_ABBR.index(m[1][0, 3].downcase))
        return __build(m[3].to_i, mo + 1, m[2].to_i, m[4] && m[4].to_i, m[5] && m[5].to_i, m[6] && m[6].to_i, nil, m[7], now)
      end
      if (m = /\A(\d{1,2}):(\d{2})(?::(\d{2}))?\s*#{zre}?\z/.match(s))
        return __build(now.year, now.month, now.day, m[1].to_i, m[2].to_i, m[3] && m[3].to_i, nil, m[4], now)
      end
      raise ArgumentError, "no time information in #{str.inspect}" unless s =~ /\d/
      Host.missing!("Time.parse of #{s.inspect}")
    end

    def iso8601(str)
      s = str.to_s.strip
      m = /\A(-?\d{4,})-(\d\d)-(\d\d)(?:T(\d\d):(\d\d):(\d\d)(?:\.(\d+))?(Z|[-+]\d\d:\d\d)?)?\z/.match(s)
      raise ArgumentError, "invalid xmlschema format: #{str.inspect}" unless m
      __build(m[1].to_i, m[2].to_i, m[3].to_i, m[4].to_i, m[5].to_i, m[6].to_i, m[7] && (m[7] + "000000000")[0, 9].to_i, m[8], Time.now)
    end
    alias xmlschema iso8601

    def httpdate(str)
      m = /\A[A-Za-z]{3}, (\d\d) ([A-Za-z]{3}) (\d{4}) (\d\d):(\d\d):(\d\d) GMT\z/.match(str.to_s.strip)
      raise ArgumentError, "not RFC 2616 compliant date: #{str.inspect}" unless m && (mo = MONTH_ABBR.index(m[2].downcase))
      Time.utc(m[3].to_i, mo + 1, m[1].to_i, m[4].to_i, m[5].to_i, m[6].to_i)
    end

    def rfc2822(str)
      m = /\A(?:[A-Za-z]{3},\s*)?(\d{1,2}) ([A-Za-z]{3}) (\d{4}) (\d\d):(\d\d)(?::(\d\d))? ([-+]\d{4}|[A-Z]{1,3})\z/.match(str.to_s.strip)
      raise ArgumentError, "not RFC 2822 compliant date: #{str.inspect}" unless m && (mo = MONTH_ABBR.index(m[2].downcase))
      z = m[7]
      z = z[0, 3] + ":" + z[3, 2] if z =~ /\A[-+]\d{4}\z/
      __build(m[3].to_i, mo + 1, m[1].to_i, m[4].to_i, m[5].to_i, (m[6] || 0).to_i, nil, z == "-00:00" ? "UTC" : z, Time.now)
    end
    alias rfc822 rfc2822

    def strptime(str, fmt, now = nil)
      now ||= Time.now
      str = str.to_str
      fmt = fmt.to_str
      f = { }
      pos = 0
      i = 0
      bad = proc { raise ArgumentError, "invalid date or strptime format - '#{str}' '#{fmt}'" }
      num = proc do |maxw, signed|
        m = (signed ? /\A[-+]?\d{1,#{maxw}}/ : /\A\d{1,#{maxw}}/).match(str[pos..-1] || "")
        bad.call unless m
        pos += m[0].size
        m[0].to_i
      end
      names = proc do |list|
        rest = str[pos..-1] || ""
        found = nil
        list.each_with_index do |n, k|
          if rest[0, n.size].downcase == n.downcase
            found = [n, k] if found.nil? || n.size > found[0].size
          end
        end
        bad.call unless found
        pos += found[0].size
        found[1]
      end
      while i < fmt.size
        c = fmt[i]
        if c == "%" && i + 1 < fmt.size
          i += 1
          d = fmt[i]
          d = (i += 1; fmt[i]) if d == "-" || d == "_" || d == "0" || d == "^" || d == "#"
          case d
          when "Y" then f[:year] = num.call(4, true)
          when "C" then f[:century] = num.call(2, false)
          when "y" then v = num.call(2, false); f[:year] = v < 69 ? 2000 + v : 1900 + v
          when "m" then f[:mon] = num.call(2, false)
          when "d", "e" then (pos += 1 if str[pos] == " "); f[:mday] = num.call(2, false)
          when "j" then f[:yday] = num.call(3, false)
          when "H", "k" then (pos += 1 if str[pos] == " "); f[:hour] = num.call(2, false)
          when "I", "l" then (pos += 1 if str[pos] == " "); f[:hour12] = num.call(2, false)
          when "M" then f[:min] = num.call(2, false)
          when "S" then f[:sec] = num.call(2, false)
          when "L", "N"
            m = /\A\d+/.match(str[pos..-1] || "")
            bad.call unless m
            pos += m[0].size
            f[:nsec] = (m[0] + "000000000")[0, 9].to_i
          when "p", "P"
            rest = (str[pos, 2] || "").upcase
            bad.call unless rest == "AM" || rest == "PM"
            f[:pm] = rest == "PM"
            pos += 2
          when "b", "B", "h" then f[:mon] = names.call(Time::MONTHNAMES + Time::MONTHNAMES.map { |n| n[0, 3] }) % 12 + 1
          when "a", "A" then names.call(Time::DAYNAMES + Time::DAYNAMES.map { |n| n[0, 3] })
          when "s" then f[:epoch] = num.call(20, true)
          when "z", "Z"
            m = /\A(Z|UTC|GMT|[A-Z]{3}|[-+]\d\d(?::?\d\d)?)/i.match(str[pos..-1] || "")
            bad.call unless m
            pos += m[0].size
            f[:zone] = m[0]
          when "F" then f[:year] = num.call(4, true); (bad.call unless str[pos] == "-"); pos += 1; f[:mon] = num.call(2, false); (bad.call unless str[pos] == "-"); pos += 1; f[:mday] = num.call(2, false)
          when "T", "X" then f[:hour] = num.call(2, false); (bad.call unless str[pos] == ":"); pos += 1; f[:min] = num.call(2, false); (bad.call unless str[pos] == ":"); pos += 1; f[:sec] = num.call(2, false)
          when "R" then f[:hour] = num.call(2, false); (bad.call unless str[pos] == ":"); pos += 1; f[:min] = num.call(2, false)
          when "D", "x" then f[:mon] = num.call(2, false); (bad.call unless str[pos] == "/"); pos += 1; f[:mday] = num.call(2, false); (bad.call unless str[pos] == "/"); pos += 1; v = num.call(2, false); f[:year] = v < 69 ? 2000 + v : 1900 + v
          when "%" then bad.call unless str[pos] == "%"; pos += 1
          when "n", "t" then pos += 1 while str[pos] =~ /\s/
          else Host.missing!("Time.strptime with %#{d}")
          end
        elsif c =~ /\s/
          pos += 1 while str[pos] =~ /\s/
        else
          bad.call unless str[pos] == c
          pos += 1
        end
        i += 1
      end
      bad.call if pos < str.size
      if f[:epoch]
        return Time.at(f[:epoch])
      end
      if f[:hour12]
        h = f[:hour12] % 12
        f[:hour] = f[:pm] ? h + 12 : h
      elsif f[:pm] && f[:hour] && f[:hour] < 12
        f[:hour] += 12
      end
      if f[:yday] && !f[:mon]
        y = f[:year] || now.year
        days = Time.__days(y, 1, 1) + f[:yday] - 1
        _, f[:mon], f[:mday] = Time.__civil(days)
      end
      year = f[:year] || now.year
      mon = f[:mon] || (f[:year] ? 1 : now.month)
      mday = f[:mday] || (f[:year] || f[:mon] ? 1 : now.day)
      t = __build(year, mon, mday, f[:hour] || 0, f[:min] || 0, f[:sec] || 0, f[:nsec], f[:zone], now)
      t
    end
  end

  def httpdate
    getutc.strftime("%a, %d %b %Y %H:%M:%S GMT")
  end

  def rfc2822
    strftime("%a, %d %b %Y %H:%M:%S ") + (utc? ? "-0000" : strftime("%z"))
  end
  alias rfc822 rfc2822
end
