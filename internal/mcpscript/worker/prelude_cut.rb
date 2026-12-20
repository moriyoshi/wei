# ---------------------------------------------------------------- the cut
# Everything that is not on the list is removed: the classes and methods that
# reach files, the environment, the process, the garbage collector and the
# program itself, and the one door to the host.

[:Host, :ObjectSpace, :GC, :File, :FileTest, :Dir, :IO, :ENV, :STDIN, :STDOUT, :STDERR, :Binding, :Errno].each do |c|
  Object.__send__(:remove_const, c) if Object.const_defined?(c)
end

[Kernel, Object, Kernel.singleton_class].each do |mod|
  [:`, :open, :gets, :readline, :readlines, :eval, :binding, :exit!, :instance_variable_get, :instance_variable_set,
   :instance_variables, :remove_instance_variable, :instance_variable_defined?].each do |m|
    begin
      mod.__send__(:undef_method, m)
    rescue NameError
      # not defined in this one
    end
  end
end

# $stdout and $stderr stay (print and puts write to them: they are the script's
# output), but nothing that makes another stream, or a pipe or a process, stays
# of their class.
__io = $stdout.class
[:_pipe, :_popen, :_sysclose, :for_fd, :open, :pipe, :popen, :read, :select, :sysopen, :new].each do |m|
  begin
    __io.singleton_class.__send__(:undef_method, m)
  rescue NameError
    # not there
  end
end
[:pid, :fileno, :to_i, :pread, :pwrite, :sysread, :sysseek, :syswrite, :seek, :pos=, :rewind, :readbyte, :readchar, :readline,
 :readlines, :read, :gets, :getc, :getbyte, :ungetc, :ungetbyte, :each, :each_byte, :each_char, :each_line, :close, :close_write,
 :close_on_exec=, :autoclose=, :initialize, :initialize_copy].each do |m|
  begin
    __io.__send__(:undef_method, m)
  rescue NameError
    # not there
  end
end
# A Proc would give its binding, and with it the local variables of the block
# that made it, among them the door to the host.
begin
  Proc.__send__(:undef_method, :binding)
rescue NameError
end
$stdin = nil
