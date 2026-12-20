# Put in front of every file of this directory. Output must not depend on the Ruby version:
# inspect of Hash changed in Ruby 3.4, so it is written out here.
def ins(x)
  case x
  when Hash then "{" + x.map { |k, v| ins(k) + "=>" + ins(v) }.join(", ") + "}"
  when Array then "[" + x.map { |v| ins(v) }.join(", ") + "]"
  when Range then ins(x.begin) + (x.exclude_end? ? "..." : "..") + ins(x.end)
  else x.inspect
  end
end

def t(label = nil)
  r = yield
  puts "#{label}#{label ? " " : ""}#{ins(r)}"
rescue Exception => e
  puts "#{label}#{label ? " " : ""}!! #{e.class}"
end

def tm(label = nil)
  r = yield
  puts "#{label}#{label ? " " : ""}#{ins(r)}"
rescue Exception => e
  puts "#{label}#{label ? " " : ""}!! #{e.class}: #{e.message}"
end
