# ruby>=3.4
# Pattern matching: what is raised, with which message, and what the error knows.
def try
  yield
rescue NoMatchingPatternKeyError => e
  puts "KEY #{e.class} #{e.message.inspect} key=#{ins(e.key)} matchee=#{ins(e.matchee)}"
rescue NoMatchingPatternError => e
  puts "PAT #{e.class} #{e.message.inspect}"
rescue Exception => e
  puts "OTHER #{e.class} #{e.message.inspect}"
end
try { 1 => String }
try { [1, 2] => [a] }
try { [1, 2] => [a, b, c, *] }
try { [1, 2] => [] }
try { {a: 1} => {b:} }
try { {a: 1} => {a: String} }
try { {a: 1, b: 2} => {a: 1, **nil} }
try { {a: 1} => {} }
try { 5 => 1 | 2 }
try { 5 => [x] }
try { 5 => {x:} }
try { [1, 2, 3] => [*, 9, *] }
try { [1, 2] => [*, 9, 8, *] }
try { x = 5; 6 => ^x }
try { case 1; in String; end }
try { case 1; in String; in Symbol; end }
try { case {a: 1}; in {b:}; end }
try { case {a: 1}; in {b:}; in {c:}; end }
try { case [1]; in [a, b]; end }
try { case 1; in Integer if false; end }
try { case 1; in Integer unless true; end }
try { case 1; in Integer if false; in String; end }
try { 1 => nil }
try { nil => Integer }
try { x = 3; case 4; in ^x; end }
try { case 1; in ^(1 + 1); end }
try { {a: 1} => {a: 2} }
try { {a: {b: 1}} => {a: {c:}} }
try { {a: {b: 1}} => {a: {b: 2}} }
try { Struct.new(:a).new(1) => {b:} }
try { Struct.new(:a).new(1) => [x, y] }
try { [[1, 2], 3] => [[a], b] }
try { [1, [2, 3]] => [a, [b]] }
try { "str" => Integer | Float }
try { "str" => /\d/ }
try { 7 => 1..5 }
try { :sym => String => s }
try { [] => [_, *] }
try { {} => {a:} }
try { {a: 1} => {a: Integer, b:} }
class Opaque; def inspect = '#<Opaque>'; end
try { Opaque.new => [] }
try { Opaque.new => {} }
try { 5 => Array[a] }
try { [1] => Hash }
try { case [1, 2]; in [a, b] if a > b; end }
try { case {a: 1}; in {a:} unless a == 1; end }
try { 1 => String | Symbol }
class Never; def self.===(x) = false; def self.inspect = 'NEVER'; end
try { 1 => Never }
try { [1, 2] => [Integer => a, String => b] }
try { {name: "x"} => {name: Integer} }
try { {a: 1, b: 2} => {a: 1, **nil} }
# the exception: key and matchee
try { {a: 1} => {b:} }
begin
  {a: 1, "s" => 2} => {z:}
rescue NoMatchingPatternKeyError => e
  puts [e.key, ins(e.matchee), e.is_a?(NoMatchingPatternError), e.is_a?(StandardError), NoMatchingPatternKeyError.ancestors.map(&:to_s).reject { |c| c.start_with?('DidYouMean') }.take(3)].inspect
end
t { NoMatchingPatternError.ancestors.take(3) }
t { NoMatchingPatternKeyError.superclass }
t { e = NoMatchingPatternKeyError.new("m", matchee: {a: 1}, key: :a); [e.message, e.matchee, e.key] }
t { e = NoMatchingPatternKeyError.new("m"); e.message }
t { e = NoMatchingPatternKeyError.new("m"); e.matchee }
tm { e = NoMatchingPatternKeyError.new("m"); e.key }
t { e = NoMatchingPatternKeyError.new; e.message }
t { NoMatchingPatternError.new("x").message }
# rescue by class and re-raise
t { begin; 1 => String; rescue NoMatchingPatternError; :caught; end }
t { begin; {a: 1} => {b:}; rescue NoMatchingPatternError; :caught_as_parent; end }
t { begin; {a: 1} => {b:}; rescue NoMatchingPatternKeyError; :caught_as_key; end }
t { begin; 1 => String; rescue NoMatchingPatternKeyError; :caught_as_key; rescue NoMatchingPatternError; :plain; end }
t { begin; 1 => String; rescue StandardError => e; e.class; end }
# errors from the matched object's methods go through
class Boom; def deconstruct; raise ArgumentError, "dc"; end; def deconstruct_keys(k); raise IOError, "dk"; end; end
try { case Boom.new; in [a] then 1; end }
try { case Boom.new; in {a:} then 1; end }
try { Boom.new => [a] }
class Eqq; def self.===(o); raise "eqq"; end; end
try { case 1; in Eqq then 1; end }
