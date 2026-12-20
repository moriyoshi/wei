# Prints the public methods that CRuby's core classes have, one per line:
#   Class#method  (instance), Class.method  (singleton), CONST Name (a top-level constant).
# scripts/ruby/corelist.sh runs it with several Ruby versions and keeps the union,
# which tells the built-in Ruby's fallback logic whether a method that mruby lacks is
# a Ruby method (use the host's Ruby) or a mistake in the Vagrantfile.
require "set"
%w[English ripper io/console ostruct yaml json erb securerandom fileutils pathname shellwords ipaddr socket etc open3 digest time date uri tempfile stringio forwardable singleton timeout logger benchmark base64 tmpdir find optparse pp rbconfig monitor delegate observer].each { |l| begin; require l; rescue LoadError; end }
classes = %w[BasicObject Object Kernel Module Class Comparable Enumerable String Symbol Integer Float Numeric Array Hash Range Proc Method UnboundMethod
  NilClass TrueClass FalseClass Exception StandardError Regexp MatchData Time Struct Set Math Rational Complex Random ObjectSpace GC Process File Dir IO FileTest
  Marshal Data Fiber Enumerator Enumerator::Lazy Thread Mutex Signal Etc Errno Encoding Binding Gem Kernel Warning Comparable
  Date DateTime Pathname StringIO Shellwords SecureRandom FileUtils JSON YAML Psych ERB OpenStruct IPAddr Socket Open3 Digest::MD5 Digest::SHA256 Digest::SHA1 Timeout URI Base64 Benchmark Forwardable Singleton Logger Tempfile RbConfig
  Dir File::Stat ENV
  Ractor Refinement TracePoint Thread::Queue Thread::SizedQueue Thread::ConditionVariable Thread::Mutex Process::Status Process::Tms Process::UID Process::GID Process::Sys
  ObjectSpace::WeakMap ObjectSpace::WeakKeyMap Enumerator::Yielder Enumerator::Chain Enumerator::Product Enumerator::ArithmeticSequence Enumerator::Generator
  Random::Formatter Thread::Backtrace::Location Process::Waiter Fiber::Scheduler Encoding::Converter Monitor MonitorMixin]
out = Set.new
# private methods such as Module#refine and Module#using count as methods too: a Vagrantfile that
# calls one needs a Ruby that has it. (The names that every class has and a program never calls.)
skip = %i[initialize initialize_copy initialize_dup initialize_clone respond_to_missing? method_missing]
classes.each do |n|
  c = begin; Object.const_get(n); rescue NameError; next; end
  next unless c.is_a?(Module)
  c.instance_methods(true).each { |m| out << "#{n}##{m}" }
  (c.private_instance_methods(false) + c.protected_instance_methods(false) - skip).each { |m| out << "#{n}##{m}" }
  c.singleton_methods(true).each { |m| out << "#{n}.#{m}" }
  (c.singleton_class.private_instance_methods(false) - skip).each { |m| out << "#{n}.#{m}" }
end
# the methods of the main object (using, include, public, private, define_method...) are Object's here
main = TOPLEVEL_BINDING.receiver
(main.singleton_class.private_instance_methods(false) + main.singleton_methods - skip).each { |m| out << "Object##{m}" }
# the constants inside the core classes (Process::CLOCK_MONOTONIC, File::SEPARATOR, Float::EPSILON...)
seen = {}
walk = lambda do |mod, name, depth|
  next if depth > 3 || seen[mod.object_id]
  seen[mod.object_id] = true
  mod.constants(false).sort.each do |k|
    out << "CONST #{name}::#{k}"
    v = begin; mod.const_get(k, false); rescue StandardError, LoadError, NotImplementedError; next; end
    walk.call(v, "#{name}::#{k}", depth + 1) if v.is_a?(Module)
  end
end
classes.each do |n|
  c = begin; Object.const_get(n); rescue NameError; next; end
  walk.call(c, n, 0) if c.is_a?(Module) && !%w[Object BasicObject Kernel].include?(n)
end
# Kernel functions (private instance methods of Kernel) are used as "puts", "format"...
Kernel.private_instance_methods(false).each { |m| out << "Kernel##{m}" }
Object.constants.each { |k| out << "CONST #{k}" }
%w[ENV ARGV ARGF STDIN STDOUT STDERR].each { |k| out << "CONST #{k}" }
out.sort.each { |l| puts l }
$stdout.flush

# Libraries that `require` finds in a plain Ruby installation (its standard library, its
# default gems and its bundled gems): "LIB net/http".
require "rbconfig"
dirs = %w[rubylibdir rubyarchdir].map { |k| RbConfig::CONFIG[k] }
Gem::Specification.each { |s| s.full_require_paths.each { |d| dirs << d } } if defined?(Gem::Specification)
dirs.uniq.each do |d|
  next unless File.directory?(d)
  Dir.glob("**/*.{rb,so}", base: d).each do |f|
    n = f.sub(/\.(rb|so)\z/, "")
    next if n.include?("/test/") || n.start_with?("rubygems/", "bundler/", "did_you_mean/", "error_highlight/", "syntax_suggest/", "ruby_vm/")
    puts "LIB #{n}"
  end
end
