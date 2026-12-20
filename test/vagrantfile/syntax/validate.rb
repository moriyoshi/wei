# validate.rb IN OUT: keeps the candidates that Ruby accepts as a program (the compiler of Ruby, nothing is run)
require "json"
c = JSON.parse(File.read(ARGV[0]))
ok = c.select do |x|
  begin
    RubyVM::InstructionSequence.compile("# frozen_string_literal: false\n" + x["code"])
    true
  rescue SyntaxError, StandardError
    false
  end
end
puts JSON.generate(ok.map { |x| x["id"] })
puts "#{ok.size} of #{c.size} valid"
