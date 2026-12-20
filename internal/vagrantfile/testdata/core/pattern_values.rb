# ruby>=3.0
# Pattern matching: value patterns, alternatives, arrays, captures, pins and guards.
def kind(v)
  case v
  in 0 then :zero
  in 1 | 2 | 3 then :small
  in 4..9 then :digit
  in Integer if v < 0 then :negative
  in Integer then :big
  in Float then :float
  in "" then :empty_string
  in String => s then [:string, s.size]
  in :a | :b then :ab
  in Symbol then :symbol
  in nil then :nil
  in true then :true
  in false then :false
  in /\Ax(\d+)/ then :x_number
  in ->(x) { x.respond_to?(:each) } then :enumerable
  else :other
  end
end
[0, 1, 3, 5, 9, 10, -4, 2.5, "", "ab", :a, :c, nil, true, false, [1], Object.new].each_with_index do |v, i|
  t("v#{i}") { v.is_a?(Object) && !v.is_a?(Numeric) && !v.respond_to?(:each) && !v.is_a?(String) && v.class == Object ? :obj : kind(v) }
end
t { kind("x12") }
t { kind({a: 1}) }
t { kind(1..2) }

# ranges with open ends and strings
def r(v)
  case v
  in ..0 then :le0
  in 1.. then :ge1
  in "a".."m" then :first_half
  in "n"..  then :second_half
  end
end
t { [r(-3), r(0), r(1), r(100), r("c"), r("z")] }
t { r(nil) }
t { r(0.5) }

# then on the same line, and bodies of several lines
t { case 5; in Integer then :int end }
t do
  case [1, 2]
  in [a, b]
    c = a + b
    c * 2
  end
end

# the value of the case is the value of the body; nil body
t { case 1; in Integer; end }
t { case 1; in String; in Integer; :second; end }

# case with else
t { case 1; in String then 1; else 2; end }

# constants and namespaces
module NS; class K; end; X = 5; end
t { case NS::K.new; in NS::K then :k end }
t { case 5; in NS::X then :x end }
t { case 5; in ::Integer then :top end }

# pinned values
x = 5
t { case 5; in ^x then :same end }
t { case 6; in ^x then :same end }
t { case 10; in ^(x * 2) then :double end }
t { case 11; in ^(x * 2) then :double end }
@iv = 7
$gv = 8
t { case 7; in ^@iv then :ivar end }
t { case 8; in ^$gv then :gvar end }
t { case 9; in ^@iv | ^$gv then :either end }
t { case [1, 1]; in [a, ^a] then a end }
t { case [1, 2]; in [a, ^a] then a end }
t { y = 2; case [1, 2]; in [_, ^y] then :ok end }

# a variable pattern binds anything, including nil and false
t { case nil; in x then [x] end }
t { case false; in x then [x] end }
t { case 3; in _ then :any end }
t { case [1, 2]; in [_, _] then :two end }
t { case [1, 2]; in [_a, _a] then :dup end }

# alternatives with arrays
t { case [1, 2]; in [1, _] | [_, 1] then :has1 end }
t { case [2, 1]; in [1, _] | [_, 1] then :has1 end }
t { case [2, 2]; in [1, _] | [_, 1] then :has1 else :no end }

# captures
t { case 5; in Integer => n then n + 1 end }
t { case [1, [2, 3]]; in [a, [b, *] => inner] then [a, b, inner] end }
t { case 5; in 1 | 5 => n then n end }

# guards
t { case 5; in Integer => n if n > 3 then :big end }
t { case 5; in Integer => n if n > 7 then :big else :small end }
t { case 5; in Integer => n unless n > 7 then :not_big end }
t { case 5; in Integer => n unless n < 7 then :x else :y end }
t { case [1, 2]; in [a, b] if a < b then :asc end }
t { case [2, 1]; in [a, b] if a < b then :asc else :desc end }
t { z = 0; case 5; in n if (z += 1) && n > 100 then :no else z end }

# expressions that are tested
t { 5 in Integer }
t { 5 in String }
t { [1, 2] in [_, _] }
t { {a: 1} in {a: Integer} }
t { {a: 1} in {a: String} }
t { r = (5 in Integer => n); [r, n] }
t { 5 in Integer | Float }
t { (nil in nil) }
t { if 5 in Integer then :yes else :no end }
t { :yes if 5 in Integer }
t { (5 in Integer) && (6 in Integer) }
t { !(5 in String) }
t { [(1 in Integer), (1 in String)] }
t { x1 = 1; (x1 in Integer) ? :y : :n }
t { "#{5 in Integer}" }
t { "#{case 5; in Integer then 'int' end}" }
t { [1, (case 2; in Integer then 20 end), 3] }
t { 1 + (case 2; in Integer then 20 end) + 3 }
t { [10, 20].map { |v| case v; in 10 then :ten; in 20 then :twenty end } }
t { [10, 20].map { |v| v in 10 } }
def pm_arg(*a) = a
t { pm_arg(1, (case 2; in Integer then 20 end), 3) }
t { pm_arg(1, (2 in Integer), 3, (4 in String)) }
t { pm_arg(case 1; in Integer then 2 end) }
t { pm_arg(*[1, 2], (case 3; in Integer then 30 end)) }
t { [1, 2, 3].each_with_object([]) { |v, acc| acc << (case v; in 1 | 2 then :low; in 3 then :high end) } }

# the match raises when nothing matches
t { case 1; in String then 1 end }
t { case 1; in String then 1; in Symbol then 2 end }
t { 1 => String }
t { 1 => Integer }
t { [1, 2] => [a, b]; [a, b] }
t { {k: 1} => {k:}; k }
t { (1 => Integer) }
