vals = (0..400).map { |i| i / 100.0 } + (0..300).map { |i| i / 1000.0 } + (1..200).map { |i| i * 1.1 } + (1..100).map { |i| i / 7.0 } + [0.5, 1.5, 2.5, 3.5, 0.05, 0.005, 1e-5, 123456.789, 99.995, 0.045, 1e10 + 0.5, 12345678.125]
[0, 1, 2, 3].each do |prec|
  vals.each_slice(100) do |sl|
    puts sl.map { |v| "%.#{prec}f" % v }.join(" ")
  end
end
[1, 3].each do |prec|
  vals.first(300).each_slice(60) { |sl| puts sl.map { |v| "%.#{prec}e" % v }.join(" ") }
  vals.first(300).each_slice(60) { |sl| puts sl.map { |v| "%.#{prec}g" % v }.join(" ") }
end
puts vals.first(200).map { |v| v.round(1) }.join(" ")
puts vals.first(400).map { |v| v.round(2) }.join(" ")
puts vals.first(400).map { |v| v.floor(1) }.join(" ")
puts vals.first(400).map { |v| v.ceil(1) }.join(" ")
puts vals.first(100).map { |v| (v * 100).round / 100.0 }.join(" ")
puts vals.first(100).map { |v| v.to_s }.join(" ")
puts vals.first(100).map { |v| v * 3 }.join(" ")
puts vals.first(100).map { |v| v.round }.join(" ")
puts vals.last(100).map { |v| v.to_s }.join(" ")
