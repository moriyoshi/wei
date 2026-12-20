# ruby>=3.0
require "tmpdir"
require "fileutils"
require "pathname"
dir = Dir.mktmpdir("core")
Dir.chdir(dir)
t { Dir.pwd == File.realpath(dir) }
t { File.write("a.txt", "one\ntwo\n") }
t { File.read("a.txt") }
t { File.readlines("a.txt") }
t { File.readlines("a.txt", chomp: true) }
t { File.foreach("a.txt").to_a }
t { File.foreach("a.txt").map(&:chomp) }
t { File.open("a.txt") { |f| f.gets } }
t { File.open("a.txt") { |f| f.each_line.to_a } }
t { File.open("a.txt") { |f| [f.read(3), f.read(2), f.eof?] } }
t { File.open("a.txt", "a") { |f| f.puts "three"; f.print "x", "y"; f << "z\n"; f.write("w\n", "v\n") } }
t { File.read("a.txt") }
t { File.size("a.txt") }
t { File.zero?("a.txt") }
t { File.exist?("a.txt") }
t { File.file?("a.txt") }
t { File.directory?(".") }
t { File.exist?("nope") }
t { File.basename("/a/b/c.rb") }
t { File.basename("/a/b/c.rb", ".rb") }
t { File.basename("/a/b/c.rb", ".*") }
t { File.dirname("/a/b/c.rb") }
t { File.dirname("c.rb") }
t { File.extname("/a/b/c.tar.gz") }
t { File.extname("noext") }
t { File.extname(".hidden") }
t { File.join("a", "b", "c") }
t { File.join("a/", "/b") }
t { File.join("", "x") }
t { File.split("/a/b/c") }
t { File.expand_path("x", "/a/b") }
t { File.expand_path("../x", "/a/b") }
t { File.expand_path("/a/./b/../c") }
t { File.expand_path("~") == ENV["HOME"] }
t { File.absolute_path?("/a") rescue "x" }
t { File.fnmatch("*.rb", "a.rb") }
t { File.fnmatch("*.rb", "dir/a.rb") }
t { File.fnmatch("**/*.rb", "dir/a.rb", File::FNM_PATHNAME) }
t { File.fnmatch?("a?c", "abc") }
t { File.fnmatch("*", ".hidden") }
t { File.fnmatch("*", ".hidden", File::FNM_DOTMATCH) }
t { File.fnmatch("{a,b}", "a", File::FNM_EXTGLOB) }
t { File.write("b.rb", "") }
t { Dir.mkdir("sub") }
t { Dir.mkdir("sub/deep") }
t { File.write("sub/c.rb", "x") }
t { File.write("sub/deep/d.rb", "x") }
t { File.write(".dot", "x") }
t { Dir.glob("*").sort }
t { Dir.glob("*.rb") }
t { Dir.glob("**/*.rb") }
t { Dir.glob("**/*").sort }
t { Dir.glob("*", File::FNM_DOTMATCH).sort }
t { Dir.glob("{a,b}.*").sort }
t { Dir.glob("sub/*") }
t { Dir.glob("sub/**/*.rb") }
t { Dir.glob("nothing*") }
t { Dir["*.txt", "*.rb"] }
t { Dir.glob("*.rb", base: "sub") }
t { Dir.glob(["*.txt", "*.rb"]) }
t { Dir.children(".").sort }
t { Dir.entries("sub").sort }
t { Dir.each_child("sub").to_a.sort }
t { Dir.exist?("sub") }
t { Dir.empty?("sub/deep") }
t { Dir.new("sub").children.sort }
t { Dir.foreach("sub").to_a.sort }
t { Pathname.new("a/b").join("c").to_s }
t { Pathname("/a/b").parent.to_s }
t { Pathname("a.txt").read }
t { Pathname("/a/b/c.rb").basename.to_s }
t { Pathname("/a/b/c.rb").extname }
t { Pathname("a").exist? }
t { (Pathname("/a") + "b").to_s }
t { (Pathname("/a") / "../b").to_s }
t { Pathname("/a/b").relative_path_from(Pathname("/a/c")).to_s }
t { Pathname("a//b/../c").cleanpath.to_s }
t { Pathname("sub").children.map(&:to_s).sort }
t { Pathname("sub").directory? }
t { Pathname("/").root? }
t { Pathname("a/b").each_filename.to_a }
t { Pathname("a").absolute? }
t { FileUtils.mkdir_p("x/y/z") }
t { File.directory?("x/y/z") }
t { FileUtils.touch("x/y/z/f") }
t { FileUtils.cp("a.txt", "x/a2.txt") }
t { File.read("x/a2.txt").size }
t { FileUtils.cp_r("x", "x2") }
t { Dir.glob("x2/**/*").sort }
t { FileUtils.mv("x2", "x3") }
t { File.exist?("x2") }
t { FileUtils.rm_rf("x3") }
t { File.exist?("x3") }
t { FileUtils.rm_f("nonexistent") }
t { FileUtils.rm("x/a2.txt") }
t { File.symlink("a.txt", "link") }
t { File.symlink?("link") }
t { File.readlink("link") }
t { File.realpath("link") == File.realpath("a.txt") }
t { File.lstat("link").symlink? }
t { File.stat("a.txt").size }
t { File.stat("a.txt").file? }
t { File.stat(".").directory? }
t { File.chmod(0600, "a.txt") }
t { File.stat("a.txt").mode & 0777 }
t { File.executable?("a.txt") }
t { File.readable?("a.txt") }
t { File.writable?("a.txt") }
t { File.mtime("a.txt").class }
t { File.rename("b.rb", "b2.rb") }
t { File.exist?("b2.rb") }
t { File.delete("b2.rb") }
t { File.unlink("link") }
t { File.open("bin.dat", "wb") { |f| f.write([1, 2, 255].pack("C*")) } }
t { File.binread("bin.dat").bytes }
t { File.binread("bin.dat").encoding.to_s }
t { File.read("bin.dat").bytes }
t { File.open("a.txt", "r+") { |f| f.seek(4); f.write("TWO"); f.rewind; f.read(8) } }
t { File.open("a.txt") { |f| f.seek(-3, IO::SEEK_END); f.read } }
t { File.open("a.txt") { |f| f.pos } }
t { File.open("a.txt") { |f| f.readline } }
t { File.open("a.txt") { |f| f.lineno } }
t { File.open("a.txt") { |f| f.each_char.first(2) } }
t { File.open("a.txt") { |f| f.getc } }
t { File.open("a.txt") { |f| f.readchar } }
t { File.open("a.txt") { |f| f.each_byte.first(2) } }
t { File.open("a.txt") { |f| f.path } }
t { File.open("a.txt") { |f| f.closed? } }
t { f = File.open("a.txt"); f.close; f.closed? }
t { f = File.open("a.txt"); f.close; f.read }
t { File.open("empty", "w") { }; File.read("empty") }
t { File.open("nl", "w") { |f| f.puts; f.puts "a", ["b", ["c"]]; f.puts nil; f.puts [] } ; File.read("nl") }
t { File.write("u.txt", "日本語\n") }
t { File.read("u.txt") }
t { File.read("u.txt").length }
t { File.read("u.txt", encoding: "UTF-8").length }
t { File.open("u.txt", "r:UTF-8") { |f| f.read.length } }
t { File.readlines("u.txt").first.chomp.size }
t { IO.readlines("a.txt").size }
t { IO.read("a.txt").size }
t { File.new("a.txt").read.size }
t { File.open("a.txt", File::RDONLY) { |f| f.read.size } }
t { File.open("w.txt", File::WRONLY | File::CREAT | File::TRUNC, 0644) { |f| f.write("x") } }
t { File.write("w.txt", "abc", mode: "a"); File.read("w.txt") }
t { File.write("w.txt", "Z", 1); File.read("w.txt") }
t { ENV["INCUS_CORE_TEST"] = "1"; ENV["INCUS_CORE_TEST"] }
t { ENV.fetch("INCUS_CORE_TEST") }
t { ENV.fetch("INCUS_CORE_NOPE", "d") }
t { ENV.fetch("INCUS_CORE_NOPE") }
t { ENV["INCUS_CORE_NOPE"] }
t { ENV.key?("INCUS_CORE_TEST") }
t { ENV.delete("INCUS_CORE_TEST") }
t { ENV.key?("INCUS_CORE_TEST") }
t { ENV["X_NUM"] = 5 }
t { ENV["X_A"] = "a"; ENV.to_h["X_A"] }
t { ENV.keys.include?("X_A") }
t { ENV.select { |k, v| k == "X_A" } }
t { ENV.map { |k, v| k }.include?("X_A") }
t { ENV.values_at("X_A") }
t { ENV.class }
t { ENV.inspect.class }
t { ENV.to_a.class }
t { ENV.each { |k, v| }.class }
t { ENV.fetch("HOME").class }
t { ENV["HOME"].class }
t { ENV.dig("HOME").class rescue "x" }
t { ARGV.class }
t { $0.class }
t { $PROGRAM_NAME.class }
t { [$stdout.class, $stderr.class, $stdin.class] }
t { $stdout.tty? }
t { STDOUT.fileno }
t { $stdout.respond_to?(:puts) }
t { $/.inspect }
t { $,.inspect }
t { $;.inspect }
t { RUBY_VERSION >= "2.7" }
t { RUBY_ENGINE.class }
t { RUBY_PLATFORM.class }
t { RbConfig::CONFIG["host_os"].class }
t { Process.pid.class }
t { Process.clock_gettime(Process::CLOCK_MONOTONIC).class }
t { Process.clock_gettime(Process::CLOCK_REALTIME, :millisecond).class }
t { Time.now.class }
t { (Time.now - Time.now).class }
t { Time.now.to_i.class }
t { Gem::Version.new("1.10.0") > Gem::Version.new("1.9.0") }
t { Gem::Version.new("2.0.0.pre") < Gem::Version.new("2.0.0") }
t { Gem::Version.new("1.2.3").segments }
t { Gem::Version.new("1.2.3").bump.to_s }
t { Gem::Requirement.new("~> 1.2").satisfied_by?(Gem::Version.new("1.9")) }
t { Gem::Requirement.new(">= 1.0", "< 2").satisfied_by?(Gem::Version.new("2.0")) }
t { Gem::Version.new("1.2") <=> Gem::Version.new("1.2.0") }
t { Gem::Version.correct?("1.x") ? 1 : 0 }
t { `echo hi` }
t { $?.class }
t { $?.success? }
t { $?.exitstatus }
t { `exit 3`; $?.exitstatus }
t { system("true") }
t { system("false") }
t { system("exit 2"); $?.exitstatus }
t { system("nonexistent-cmd-xyz") }
t { system("echo", "a b") }
t { system({ "FOO" => "bar" }, "echo $FOO") }
t { `echo $HOME`.chomp == ENV["HOME"] }
t { `printf 'a\nb'`.lines }
t { `echo err >&2; echo out`.chomp }
t { %x(echo x).chomp }
t { IO.popen("echo pop").read rescue "x" }
t { require "open3"; Open3.capture2("echo o3") .first }
t { require "open3"; o, s = Open3.capture2("cat", stdin_data: "in"); [o, s.success?] }
t { require "open3"; o, e, s = Open3.capture3("sh", "-c", "echo out; echo err >&2; exit 4"); [o, e, s.exitstatus] }
t { Process.respond_to?(:spawn) }
t { require "shellwords"; "a 'b c' d".shellsplit }
t { require "shellwords"; Shellwords.escape("a b'c") }
t { require "shellwords"; %w[a b\ c].shelljoin }
t { require "securerandom"; SecureRandom.hex(4).size }
t { require "securerandom"; SecureRandom.alphanumeric(5).size }
t { require "base64"; Base64.strict_encode64("hello") }
t { require "base64"; Base64.decode64("aGVsbG8=") }
t { require "base64"; Base64.urlsafe_encode64("\xff\xfe") }
t { require "digest"; Digest::SHA256.hexdigest("a") }
t { require "digest"; Digest::MD5.hexdigest("a") }
t { require "digest"; Digest::SHA1.hexdigest("a") }
t { require "digest"; Digest::SHA256.base64digest("a") }
t { require "etc"; Etc.nprocessors.class }
t { require "socket"; Socket.gethostname.class }
t { require "ostruct"; o = OpenStruct.new(a: 1); o.b = 2; [o.a, o.b, o.to_h, o[:a], o.respond_to?(:a)] }
t { require "ostruct"; OpenStruct.new(a: 1).inspect }
t { require "erb"; ERB.new("x=<%= 1 + 2 %>!").result }
t { require "erb"; ERB.new("<% [1,2].each do |i| %>i<%= i %>\n<% end %>").result }
t { require "erb"; ERB.new("<% [1,2].each do |i| -%>\ni<%= i %>\n<% end -%>\n", trim_mode: "-").result }
t { require "erb"; ERB.new("a<%# c %>b <%% x %%>").result }
t { require "erb"; x = 5; ERB.new("<%= x %>").result(binding) }
t { require "erb"; ERB::Util.html_escape("<a&b>") }
t { require "erb"; ERB.new("<%= name %>").result_with_hash(name: "n") }
t { require "forwardable"; class Fw; extend Forwardable; def_delegators :@a, :size, :first; def_delegator :@a, :last, :final; def initialize; @a = [1, 2, 3]; end; end; [Fw.new.size, Fw.new.first, Fw.new.final] }
t { require "singleton"; class Sg; include Singleton; end; Sg.instance.equal?(Sg.instance) }
t { require "singleton"; Sg.new }
t { require "delegate"; class Dl < SimpleDelegator; def extra; 1; end; end; d = Dl.new([1, 2]); [d.size, d.extra, d.map { |x| x + 1 }] }
t { require "timeout"; Timeout.timeout(5) { :ok } }
t { require "logger"; l = Logger.new($stdout); l.formatter = proc { |s, _, _, m| "#{s}:#{m}\n" }; l.info("hi"); l.debug("dbg"); l.level = Logger::WARN; l.info("no"); l.warn("w"); nil }
t { require "stringio"; io = StringIO.new; io.puts "a"; io.print "b"; io << "c"; io.printf("%d", 1); io.string }
t { require "stringio"; io = StringIO.new("l1\nl2\n"); [io.gets, io.read, io.eof?] }
t { require "stringio"; StringIO.new("a\nb").each_line.map(&:chomp) }
t { require "stringio"; io = StringIO.new("abc"); [io.getc, io.read(1), io.pos] }
t { require "stringio"; old = $stdout; $stdout = StringIO.new; puts "captured"; s = $stdout.string; $stdout = old; s }
t { require "stringio"; old = $stderr; $stderr = StringIO.new; warn "w"; s = $stderr.string; $stderr = old; s }
t { require "benchmark"; Benchmark.realtime { 1 }.class }
t { require "time"; Time.parse("2020-01-02 03:04:05 UTC").to_i }
t { require "time"; Time.iso8601("2020-01-02T03:04:05Z").to_i }
t { require "time"; Time.parse("2020-01-02T03:04:05+09:00").utc.hour }
t { require "time"; Time.utc(2020, 1, 2, 3, 4, 5).iso8601 }
t { require "date"; Date.new(2020, 2, 29).to_s }
t { require "date"; (Date.new(2020, 3, 1) - Date.new(2020, 2, 1)).to_i }
t { require "date"; Date.new(2020, 1, 31).next_month.to_s }
t { require "date"; Date.parse("2020-05-06").wday }
t { require "date"; Date.valid_date?(2021, 2, 29) }
t { require "date"; Date.leap?(2000) }
t { require "date"; (Date.new(2020, 1, 1)..Date.new(2020, 1, 3)).map(&:day) }
t { require "date"; Date.new(2020, 1, 1).strftime("%b %e %Y") }
t { require "uri"; u = URI.parse("https://user@example.com:8443/p/a?q=1#f"); [u.scheme, u.host, u.port, u.path, u.query, u.fragment, u.userinfo] }
t { require "uri"; URI.parse("http://example.com").port }
t { require "uri"; URI.join("http://a/b/c", "../d").to_s }
t { require "uri"; URI.encode_www_form(a: 1, b: "x y") }
t { require "uri"; URI.decode_www_form_component("a%20b+c") }
t { require "uri"; URI.parse("not a uri") }
t { require "json"; JSON.parse('{"a":[1,2,{"b":null}]}') }
t { require "json"; JSON.generate({ "a" => [1, nil, "x"] }) }
t { require "json"; { "a" => 1 }.to_json }
t { require "yaml"; YAML.load("a: 1\nb: [x, y]\n") }
t { require "yaml"; { "a" => 1, "b" => ["x"] }.to_yaml }
Dir.chdir("/")
FileUtils.rm_rf(dir)
