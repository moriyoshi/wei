# ruby>=3.4
a = [1, 2, 3]
t("n1") { a.first(-1) }
t("n2") { a.last(-1) }
t("n3") { a.take(-1) }
t("n4") { a.drop(-1) }
t("n5") { a.sample(-1) }
t("n6") { a.cycle(-1).to_a }
t("n7") { a.each_slice(0).to_a }
t("n8") { a.each_cons(0).to_a }
t("n9") { a[1, -1] }
t("n10") { a[-5, 2] }
t("n11") { a[5, 2] }
t("n12") { a[3, 2] }
t("n13") { a[1..-5] }
t("n14") { a * -1 }
t("n15") { a.rotate(-1) }
t("n16") { a.min(-1) }
t("n17") { a.combination(-1).to_a }
t("n18") { a.flatten(-1) }
t("n19") { a.fill(0, -1) }
t("n20") { "abc"[1, -1] }
t("n21") { "abc"[-5, 2] }
t("n22") { "abc"[3, 2] }
t("n23") { "abc"[4, 2] }
t("n24") { "abc".ljust(-1) }
t("n25") { "abc".first(2) }
t("n26") { "abc" * 0 }
t("n27") { "abc".slice(1..-5) }
t("n28") { (1..3).each_slice(0).to_a }
t("n29") { [1, 2, 3].insert(-5, 1) }
t("n30") { [1, 2, 3].values_at(5, -5, 1) }
t("n31") { [1, 2].zip }
t("n33") { [1, 2, 3].dig(0, 1) }
t("n34") { {a: 1}.dig(:a, :b) }
t("n35") { [1, 2, 3].sum("a") }
t("n36") { [[1, 2], [3]].to_h }
t("n37") { [1, 2, 3].fetch(-5) }
t("n38") { [1, 2, 3].fetch(5, :d) }
t("n39") { Array.new(2) { |i| i * 2 } }
t("n40") { Array.new(3, 0) }
t("n41") { [1, 2, 3].first(2.5) }
t("n42") { [1, 2, 3].first("a") }
t("n43") { [nil, 1].compact! }
t("n44") { [1].compact! }
t("n45") { [1, 1].uniq! }
t("n46") { [1].uniq! }
t("n47") { [1].flatten! }
t("n48") { "a".chomp! }
t("n49") { "a".strip! }
t("n50") { "a".sub!("x", "y") }
t("n51") { "a".squeeze! }
t("n52") { [3, 1].sort! }
t("n53") { [1].reject! { false } }
t("n54") { [1].select! { true } }
t("n55") { {a: 1}.reject! { false } }
t("n56") { {a: 1}.select! { true } }
t("n57") { {a: 1}.compact! }
t("n58") { "ab".delete_prefix!("x") }
t("n59") { "ab".capitalize! }
t("n60") { "Ab".downcase! }
