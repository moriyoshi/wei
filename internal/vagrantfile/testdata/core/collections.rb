# ruby>=3.0
a = [5, 3, 8, 1, 9, 2]
t { a.sort }
t { a.sort { |x, y| y <=> x } }
t { a.sort_by { |x| -x } }
t { a.min }
t { a.max }
t { a.minmax }
t { a.min(2) }
t { a.max(2) }
t { a.min_by { |x| (x - 4).abs } }
t { a.max_by { |x| x % 5 } }
t { a.sum }
t { a.sum(0.0) }
t { a.sum { |x| x * 2 } }
t { [0.1] * 10 == [0.1] * 10 }
t { ([0.1] * 10).sum }
t { ([0.1] * 10).inject(:+) }
t { [1, 2, 3].sum / 3 }
t { [1, 2, 3].sum.fdiv(3) }
t { a.inject(:+) }
t { a.inject(10) { |s, x| s + x } }
t { a.reduce(1, :*) }
t { a.take(2) }
t { a.drop(4) }
t { a.take_while { |x| x > 2 } }
t { a.drop_while { |x| x > 2 } }
t { a.first }
t { a.first(2) }
t { a.last(2) }
t { a.each_slice(4).to_a }
t { a.each_cons(5).to_a }
t { a.each_with_index.map { |x, i| x * i } }
t { a.each_with_object([]) { |x, m| m << x * 2 } }
t { a.map.with_index(1) { |x, i| [i, x] } }
t { a.partition(&:even?) }
t { a.group_by(&:odd?) }
t { a.group_by { |x| x % 3 } }
t { a.chunk_while { |x, y| y == x + 1 }.to_a }
t { a.slice_when { |x, y| y < x }.to_a }
t { a.select(&:even?) }
t { a.reject(&:even?) }
t { a.find { |x| x > 5 } }
t { a.find_index(8) }
t { a.index { |x| x > 5 } }
t { a.count(&:even?) }
t { a.count(3) }
t { a.tally }
t { %w[a b a c a].tally }
t { %w[a b a c a].tally.sort_by { |k, v| [-v, k] } }
t { a.zip(a.rotate) }
t { a.zip([1, 2], [3]) }
t { a.each_slice(2).map(&:sum) }
t { a.rotate(2) }
t { a.rotate(-1) }
t { a.reverse }
t { a.include?(8) }
t { a.any? { |x| x > 8 } }
t { a.all?(Integer) }
t { a.none?(String) }
t { a.one? { |x| x > 8 } }
t { a.any? }
t { [].any? }
t { [nil, false].any? }
t { [nil, 1].compact }
t { [[1, 2], [3, [4]]].flatten }
t { [[1, 2], [3, [4]]].flatten(1) }
t { [1, 2, 2, 3, 3, 3].uniq }
t { [1, 2, 3, 4].uniq { |x| x % 2 } }
t { [1, 2] + [3] }
t { [1, 2, 3] - [2] }
t { [1, 2] * 2 }
t { [1, 2] * "," }
t { [1, 2, 3] & [2, 3, 4] }
t { [1, 2, 3] | [2, 3, 4] }
t { [3, 1, 2] <=> [3, 1, 3] }
t { [1, 2] == [1, 2] }
t { [[1, 2], [3, 4]].transpose }
t { [[1, 2], [3, 4]].to_h }
t { [[1, 2], [3, 4]].to_h { |a, b| [b, a] } }
t { [1, 2, 3].to_h { |x| [x, x * x] } }
t { [1, 2, 3].product([4, 5]) }
t { [1, 2, 3].combination(2).to_a }
t { [1, 2, 3].permutation(2).count }
t { [1, 2, 3, 4].each_slice(2).to_h }
t { (1..10).step(3).to_a }
t { (1..10).each_slice(3).to_a }
t { (1..Float::INFINITY).lazy.map { |x| x * 2 }.select { |x| x % 3 == 0 }.first(3) }
t { (1..3).flat_map { |x| [x, x] } }
t { (1..3).each_entry.to_a }
t { (1..3).zip(4..6) }
t { (1..6).each_cons(2).map { |a, b| b - a } }
t { [1, 2, 3].cycle.first(7) }
t { [1, 2, 3].each_entry.to_a }
t { [3, 1, 2].sort.reverse }
t { %w[pear fig apple].sort_by { |w| [w.size, w] } }
t { %w[pear fig apple].sort_by(&:size) }
t { %w[pear fig apple].max_by(&:length) }
t { %w[b a c].sort!.first }
t { a.dup.push(1).size }
t { b = [1, 2, 3]; b << 4; b.unshift(0); b.pop; b.shift; b }
t { b = [1, 2, 3, 4, 5]; b.delete_if(&:even?); b }
t { b = [1, 2, 3, 4, 5]; b.delete(3); b }
t { b = [1, 2, 3, 4, 5]; b.delete_at(1); b }
t { b = [1, 2, 3, 4, 5]; b.slice!(1, 2); b }
t { b = [1, 2, 3, 4, 5]; b.insert(2, :x); b }
t { b = [1, 2, 3]; b.concat([4], [5]); b }
t { b = [1, 2, 3]; b.fill(0); b }
t { b = [3, 1, 2]; b.sort!; b.map!(&:to_s); b }
t { b = [1, 2, 3]; b.select! { |x| x > 1 }; b }
t { b = [1, 2, 3]; b.reject! { |x| x > 5 } }
t { b = [1, 2, 3]; b.keep_if { |x| x > 1 }; b }
t { b = [1, nil]; b.compact!; b }
t { b = [1, 1]; b.uniq! }
t { b = [1, 2]; b.flatten! }
t { b = [1, 2, 3]; b.replace([9]); b }
t { b = [1, 2, 3]; b.clear; b }
t { b = [1, 2, 3, 4]; b.values_at(0, 2, 5) }
t { b = [1, 2, 3, 4]; b.dig(0) }
t { [[1, [2]]].dig(0, 1, 0) }
t { [1, 2, 3, 4][1..] }
t { [1, 2, 3, 4][1...-1] }
t { [1, 2, 3, 4][-2, 2] }
t { [1, 2, 3, 4][5] }
t { [1, 2, 3, 4][4, 1] }
t { [1, 2, 3, 4][5, 1] }
t { [1, 2, 3, 4].fetch(1) }
t { [1, 2, 3, 4].fetch(9) }
t { [1, 2, 3, 4].fetch(9, :d) }
t { [1, 2, 3, 4].sample.class }
t { [1, 2, 3, 4].shuffle.size }
t { [1, 2, 3].each_with_index.to_a }
t { Array.new(3) { |i| i * i } }
t { Array.new(2, "x") }
t { Array.new(3) }
t { [1, 2, 3].first(10) }
t { [1, [2, [3, [4]]]].flatten(2) }
t { [4, 5].each_with_index.to_h }
t { [1, 2, 3].filter_map { |x| x * 2 if x.odd? } }
t { [1, 2, 3].each_cons(2).to_a }
t { [1, 2, 3].sum { |x| x.to_f } }
t { ["a", "b"].each_with_index.map { |s, i| "#{i}:#{s}" } }
t { [1, 2, 3].inspect }
t { ins([1, "a", :b, nil, 1.5, [2], { c: 1 }]) }
t { [1, 2, 3].join("-") }
t { [1, [2, [3]]].join(",") }
t { [nil, 1].join("-") }
t { [1, 2, 3].pack("C*").bytes }
t { %w[a b c].each_slice(2).map(&:join) }
t { %w[a b c].zip(1..3).flatten }
t { %w[a b c].each_with_index.select { |c, i| i > 0 }.map(&:first) }
t { %w[x y z].rotate.first }
t { [1, 2, 3].bsearch { |x| x >= 2 } }
t { [1, 2, 3, 4].sum.to_f / 4 }
t { [3, 1, 2].minmax }
t { [[1, :a], [1, :b], [0, :c]].sort_by(&:first).map(&:last).size }
t { [[2, "b"], [1, "a"]].sort }
t { [[2, "b"], [1, "a"]].min }
t { ["b", "B", "a"].sort }
t { ["b", "B", "a"].sort_by(&:downcase).size }
t { ["b", "B", "a"].sort(&:casecmp).first }
t { [0.5, 1, 2r].sort rescue "x" }
t { [1, 2.0].max }
t { [1, "a"].sort }
t { [1, nil].max }
t { [].max }
t { [].sum }
t { [].inject(:+) }
t { [1].inject { |a, b| a + b } }
t { [].first }
t { [].first(2) }
t { [].sample }
t { [].min_by { |x| x } }
t { [[1, 2], [3, 4]].map { |a, b| a + b } }
t { [[1, 2], [3, 4]].each_with_index.map { |(a, b), i| a + b + i } }
t { [[1, [2, 3]]].map { |a, (b, c)| a + b + c } }
t { [1, 2, 3].each_slice(2).map { |a, b| [a, b] } }
t { x, *y = [1, 2, 3]; [x, y] }
t { *x, y = [1, 2, 3]; [x, y] }
t { x, (y, z), w = 1, [2, 3], 4; [x, y, z, w] }
t { x, y = 1; [x, y] }
t { x, y = [1, 2], 3; [x, y] }
t { a, b = b, a = 1, 2 rescue "e" }
t { h = { a: 1 }; k, v = h.first; [k, v] }
t { def m(*a, **k, &b) = [a, k] rescue 1; 1 }
h = { "b" => 2, "a" => 1, "c" => 3 }
t { h.keys }
t { h.values }
t { h.sort.to_h }
t { h.sort_by { |k, v| -v }.first }
t { h.min_by { |k, v| v } }
t { h.max_by { |k, v| v } }
t { h.sum { |k, v| v } }
t { h.map { |k, v| [k, v * 2] }.to_h }
t { h.to_a }
t { h.transform_values { |v| v * 10 } }
t { h.transform_keys(&:to_sym) }
t { h.transform_keys({ "a" => "x" }) }
t { h.select { |k, v| v > 1 } }
t { h.filter_map { |k, v| k if v > 1 } }
t { h.reject { |k, v| v > 1 } }
t { h.partition { |k, v| v > 1 } }
t { h.group_by { |k, v| v.odd? } }
t { h.find { |k, v| v == 2 } }
t { h.count { |k, v| v > 1 } }
t { h.each_with_index.map { |(k, v), i| "#{i}#{k}#{v}" } }
t { h.each_with_object({}) { |(k, v), m| m[v] = k } }
t { h.invert }
t { h.key(2) }
t { h.any? { |k, v| v > 2 } }
t { h.all? { |k, v| v > 0 } }
t { h.fetch("a") }
t { h.fetch("z") }
t { h.fetch("z", 0) }
t { h.fetch("z") { |k| k * 2 } }
t { h.dig("a") }
t { h["z"] }
t { h.key?("a") }
t { h.value?(3) }
t { h.member?("q") }
t { h.size }
t { h.merge({ "d" => 4 }) }
t { h.merge({ "a" => 9 }) { |k, o, n| o + n } }
t { h.merge({ "a" => 9 }, { "a" => 10 }) }
t { h.slice("a", "z") }
t { h.except("a") }
t { h.values_at("a", "z") }
t { h.fetch_values("a", "b") }
t { h.to_a.flatten }
t { h.first }
t { h.first(2) }
t { h.entries.last }
t { h.each_slice(2).to_a }
t { h.zip([1, 2, 3]).first }
t { h.length }
t { h.sum { |_, v| v.to_f } }
t { ins(h) }
t { Hash.new(0).tap { |c| "hello".each_char { |ch| c[ch] += 1 } } }
t { Hash.new { |hh, k| hh[k] = [] }.tap { |g| g[:a] << 1; g[:a] << 2; g[:b] << 3 } }
t { Hash.new(5).fetch(:x, 1) }
t { Hash.new(5)[:x] }
t { Hash.new(5).default }
t { Hash.new { |hh, k| k.to_s * 2 }[:ab] }
t { Hash[[[1, 2], [3, 4]]] }
t { Hash[1, 2, 3, 4] }
t { { a: 1 }.merge(b: 2) }
t { { a: 1, "b" => 2, 3 => 4, nil => 5, [1] => 6, 1.5 => 7 } }
t { { a: { b: { c: 1 } } }.dig(:a, :b, :c) }
t { { a: nil }.compact }
t { { a: 1 }.to_a }
t { { a: 1 }.map { |k, v| [k.to_s, v] }.to_h }
t { { a: 1, b: 2 }.each_pair.to_a }
t { { a: 1, b: 2 }.sum { |k, v| v } }
t { { a: 1, b: 2 }.min_by { |k, v| -v } }
t { { a: 1, b: 2 }.sort_by { |k, v| -v } }
t { { a: 1, b: 2 }.find_all { |k, v| v > 1 } }
t { { a: 1, b: 2 }.each_cons(2).to_a }
t { { a: 1, b: 2 }.flat_map { |k, v| [k] * v } }
t { { a: 1, b: 2 }.reduce(0) { |s, (k, v)| s + v } }
t { { a: 1, b: 2 }.inject { |a, b| a + b } }
t { { b: 1, a: 2 }.sort }
t { { b: 1, a: 2 }.min }
t { { a: 1 }.eql?({ a: 1 }) }
t { { a: 1 }.hash == { a: 1 }.hash }
t { { a: 1, b: 2 } == { b: 2, a: 1 } }
t { { a: 1 } <= { a: 1, b: 2 } }
t { hh = { a: 1 }; hh[:b] = 2; hh.delete(:a); hh[:a] = 3; hh.keys }
t { hh = { a: 1, b: 2 }; hh.delete(:z) }
t { hh = { a: 1, b: 2 }; hh.delete(:z) { |k| "no #{k}" } }
t { hh = { a: 1, b: 2 }; hh.delete_if { |k, v| v > 1 }; hh }
t { hh = { a: 1, b: 2 }; hh.keep_if { |k, v| v > 1 }; hh }
t { hh = { a: 1, b: 2 }; hh.select! { |k, v| v > 5 }; hh }
t { hh = { a: 1, b: 2 }; hh.reject! { |k, v| v > 5 } }
t { hh = { a: 1, b: 2 }; hh.update(c: 3); hh }
t { hh = { a: 1, b: 2 }; hh.store(:z, 0); hh }
t { hh = { a: 1, b: 2 }; hh.shift; hh }
t { hh = { a: 1, b: 2 }; hh.clear }
t { hh = { a: 1, b: 2 }; hh.replace({ x: 1 }); hh }
t { hh = { a: 1 }; hh.freeze; hh[:b] = 1 }
t { hh = { a: 1 }; hh.default = 7; hh[:q] }
t { hh = { a: 1 }; hh.to_a.transpose }
t { { a: 1 }.key?(:a) && { a: 1 }.include?(:a) }
t { { 1 => :a, 1.0 => :b } }
t { { 1 => :a }[1.0] }
t { { "a" => 1 }.transform_keys(&:to_sym) }
t { { a: 1 }.filter_map { |k, v| v } }
t { { a: 1 }.each_entry.to_a }
t { { [1, 2] => 3 }[[1, 2]] }
t { { a: 1 }.then { |hh| hh.merge(b: 2) } }
t { { a: 1 }.any? }
t { {}.empty? }
t { {}.sum }
t { { a: 1 }.sum([]) rescue "e" }
require "set"
t { Set.new([1, 2, 3]).include?(2) }
t { Set.new([1, 2, 2]).size }
t { (Set[1, 2] | Set[2, 3]).to_a.sort }
t { (Set[1, 2] & Set[2, 3]).to_a.sort }
t { (Set[1, 2] - Set[2, 3]).to_a.sort }
t { (Set[1, 2] ^ Set[2, 3]).to_a.sort }
t { Set[1, 2].subset?(Set[1, 2, 3]) }
t { Set[1, 2].to_a }
t { s = Set.new; s << 1 << 1; s.add?(1) }
t { Set[3, 1, 2].sort }
t { Set[1, 2].map { |x| x * 2 } }
t { Set[1, 2].to_a.inspect }
t { Set[1, 2] == Set[2, 1] }
t { [1, 1, 2].to_set.size }
Point = Struct.new(:x, :y) do
  def dist; Math.sqrt(x * x + y * y); end
end
t { Point.new(3, 4).dist }
t { Point.new(3, 4).to_a }
t { Point.new(3, 4).to_h }
t { Point.new(3, 4) == Point.new(3, 4) }
t { Point.new(3, 4).inspect }
t { Point.new(3).y }
t { Point.new(3, 4).x = 5 }
t { Point.members }
t { Point.new(1, 2).each.to_a }
t { x, y = *Point.new(1, 2); [x, y] }
KW = Struct.new(:a, :b, keyword_init: true)
t { KW.new(a: 1, b: 2).to_h }
t { KW.new(a: 1).b }
t { Point.new(1, 2, 3) }
