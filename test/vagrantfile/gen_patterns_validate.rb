File.readlines(ARGV[0]).each do |l|
  i, p = l.chomp.split("\t", 2)
  begin
    RubyVM::InstructionSequence.compile("case 1; in #{p} then 1; end")
    print i, " "
  rescue SyntaxError
  end
end
