# ruby>=3.4
require "time"
require "date"
ENV["TZ"] = "UTC"
tm { Time.utc(2024, 13, 1) }
tm { Time.utc(2024, 1, 32) }
tm { Time.utc(2024, 1, 1, 25) }
tm { Time.utc(2024, 1, 1, 0, 60) }
tm { Time.utc("x") }
tm { Time.at("1") }
tm { Time.at(nil) }
tm { Time.utc(2024) + Time.utc(2024) }
tm { Time.utc(2024) + "a" }
tm { Time.utc(2024) - "a" }
tm { Time.new(2024, 1, 1, 0, 0, 0, "bogus") }
tm { Time.utc(2024, 1, 1).strftime(nil) }
tm { Time.utc(2024, 1, 1) <=> 1 }
tm { Time.new("2024-05-06 07:08:09").to_a.first(6) }
tm { Time.new("x") }
tm { Time.at(0.3).nsec }
tm { Time.at(1.1).nsec }
tm { Time.at(-1.5).utc.to_s }
tm { Time.at(-1.5).utc.nsec }
tm { Time.at(5, 250, :millisecond).utc.inspect }
tm { Time.at(5, 250).utc.inspect }
tm { Time.at(5, 250, :nsec).utc.inspect }
tm { Time.at(0, in: "+09:00").to_s }
tm { Time.at(0, in: "UTC").to_s }
tm { Time.at(0, in: "Z").utc? }
tm { Time.new(2000, 1, 1, in: "-05:00").to_s }
tm { Time.utc(2000, 1, 1).localtime("+05:30").to_s }
tm { Time.utc(2000, 1, 1).localtime("+05:30").inspect }
tm { Time.new(2000, 1, 1, 0, 0, 0, 3600).zone }
tm { Time.new(2000, 1, 1, 0, 0, 0, "+01:00").utc_offset }
tm { Time.utc(2000, 1, 1, 0, 0, 59.999999).strftime("%L %N %6N %3N") }
tm { Time.utc(2000, 1, 1).subsec }
tm { Time.utc(2000, 1, 1, 0, 0, 1.25).subsec }
tm { Time.utc(2000, 1, 1, 0, 0, 1.25).to_r }
tm { Time.utc(2000, 1, 1, 0, 0, 1, 500).usec }
tm { Time.utc(2000, 12, 31).strftime("%G-%V-%u %g %U %W") }
tm { Time.utc(2021, 1, 3).strftime("%G-%V-%u %g %U %W") }
tm { Time.utc(5, 1, 1).strftime("%Y|%C|%y") }
tm { Time.utc(1969, 12, 31, 23, 59, 59).to_i }
tm { Time.utc(1969, 12, 31, 23, 59, 59).to_a }
tm { Time.utc(2000, 1, 1).strftime("%-m/%-d/%y %l:%M %p") }
tm { Time.utc(2000, 1, 1, 15).strftime("%I %l %k %P %#p %^p") }
tm { Time.utc(2000, 1, 1).strftime("%v|%+|%c|%x|%X|%r|%R|%T|%D|%F") }
tm { Time.utc(2000, 1, 1).strftime("%10A|%-10A|%^10A|%010d|%_5m|%-5m|%5S") }
tm { Time.utc(2000, 1, 1).strftime("%Q %E %Ey %Od %") }
tm { Time.utc(2000, 1, 1).strftime("%:z|%::z|%:::z|%z|%Z|%s") }
tm { Time.new(2000, 1, 1, 0, 0, 0, "+09:30").strftime("%:z|%::z|%:::z|%z|%Z|%s") }
tm { Time.new(2000, 1, 1, 0, 0, 0, "-03:00").strftime("%:z|%::z|%:::z|%z|%-z|%_z|%10z|%_10z") }
tm { [Time.utc(2000).monday?, Time.utc(2000).saturday?] }
tm { Time.utc(2000, 1, 1) == Time.utc(2000, 1, 1, 0, 0, 0.0) }
tm { Time.utc(2000, 1, 1).eql?(Time.utc(2000, 1, 1)) }
tm { Time.utc(2000, 1, 1).frozen? }
tm { Time.utc(2000, 1, 1, 12, 30, 45.678).round(1).inspect }
tm { Time.utc(2000, 1, 1, 12, 30, 45.678).floor(2).inspect }
tm { Time.utc(2000, 1, 1, 12, 30, 45.678).ceil.inspect }
tm { Time.utc(2000, "Feb", "29", "1", "2", "3").to_s }
tm { Time.utc(2000, 1, 1).deconstruct_keys([:year, :month]) }
tm { Time.utc(2000, 1, 1).httpdate }
tm { Time.utc(2000, 1, 1).rfc2822 }
tm { Time.httpdate("Sat, 01 Jan 2000 00:00:00 GMT").to_i }
tm { Time.rfc2822("Sat, 01 Jan 2000 00:00:00 +0000").to_i }
tm { Time.parse("2000-01-01 12:34").to_a.first(6) }
tm { Time.parse("Jan 5 2000 10:00 UTC").to_i }
tm { Time.parse("12:30").class }
tm { Time.strptime("2000-01-01 12:34:56 +0900", "%Y-%m-%d %H:%M:%S %z").to_i }
tm { Time.strptime("5/6/24", "%m/%d/%y").to_a.first(6) }
tm { Time.strptime("1700000000", "%s").to_i }
tm { Time.strptime("x", "%Y") }
tm { Time.local(2000, 1, 1).utc_offset }
tm { Time.local(2000, 6, 1).zone }
tm { Time.mktime(2000, 1, 1).to_s }
tm { Time.now.class }
tm { Time.now.utc? }
tm { Time.now.year >= 2024 }
tm { (Time.now - Time.now).abs < 1 }
tm { Time.now(in: "+09:00").utc_offset }
ENV["TZ"] = "Asia/Tokyo"
tm { Time.local(2000, 1, 1).to_s }
tm { Time.local(2000, 1, 1).zone }
tm { Time.local(2000, 1, 1).utc_offset }
tm { Time.at(0).to_s }
tm { Time.at(0).inspect }
tm { Time.at(0).utc.to_s }
tm { Time.parse("2000-01-01 12:00").to_s }
tm { Time.parse("2000-01-01 12:00 UTC").to_s }
tm { Time.parse("2000-01-01 12:00 +0100").to_s }
tm { Time.local(2000, 1, 1).strftime("%Z %z %s") }
ENV["TZ"] = "America/New_York"
tm { Time.local(2024, 3, 10, 1, 59, 59).to_s }
tm { (Time.local(2024, 3, 10, 1, 59, 59) + 1).to_s }
tm { Time.local(2024, 7, 1).zone }
tm { Time.local(2024, 7, 1).dst? }
tm { Time.local(2024, 1, 1).dst? }
tm { Time.local(2024, 11, 3, 12).utc_offset }
tm { Time.at(1_700_000_000).strftime("%F %T %Z") }
tm { Time.at(1_700_000_000).utc.strftime("%F %T %Z") }
ENV["TZ"] = "JST-9"
tm { Time.local(2000, 1, 1).to_s }
tm { Time.local(2000, 1, 1).zone }
ENV["TZ"] = "UTC"
tm { Date.new(2024, 2, 29).to_s }
tm { (Date.new(2024, 3, 1) - Date.new(2024, 2, 1)).to_i }
tm { Date.new(2024, 1, 31) >> 1 }
tm { Date.parse("2024-05-06").wday }
tm { Date.valid_date?(2023, 2, 29) }
tm { Date.new(2024, 5, 6).strftime("%A %B %-d") }
tm { Date.new(2024, 5, 6).next_day(3).to_s }
tm { Date.leap?(2100) }
tm { Time.utc(2024, 1, 1).to_date.to_s }
