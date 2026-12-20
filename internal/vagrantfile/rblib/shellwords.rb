module Shellwords
  def shellsplit(line)
    words = []
    field = nil
    i = 0
    n = line.length
    while i < n
      c = line[i]
      if c =~ /\s/
        words << field if field
        field = nil
        i += 1
      elsif c == "'"
        j = line.index("'", i + 1)
        raise ArgumentError, "Unmatched quote: #{line.inspect}" unless j
        field = (field || +"") + line[i + 1...j]
        i = j + 1
      elsif c == '"'
        j = i + 1
        buf = +""
        loop do
          raise ArgumentError, "Unmatched quote: #{line.inspect}" if j >= n
          d = line[j]
          if d == '"'
            break
          elsif d == "\\" && j + 1 < n
            e = line[j + 1]
            if "$`\"\\\n".include?(e)
              buf << e
            else
              buf << d << e
            end
            j += 2
          else
            buf << d
            j += 1
          end
        end
        field = (field || +"") + buf
        i = j + 1
      elsif c == "\\"
        field = (field || +"") + (i + 1 < n ? line[i + 1] : "")
        i += 2
      else
        field = (field || +"") + c
        i += 1
      end
    end
    words << field if field
    words
  end
  alias shellwords shellsplit
  alias split shellsplit

  def shellescape(str)
    str = str.to_s
    return "''" if str.empty?
    str = str.dup
    str.gsub!(/[^A-Za-z0-9_\-.,:+\/@\n]/, "\\\\\\&")
    str.gsub!(/\n/, "'\n'")
    str
  end
  alias escape shellescape

  def shelljoin(array)
    array.map { |arg| shellescape(arg) }.join(" ")
  end
  alias join shelljoin

  module_function :shellsplit, :shellwords, :split, :shellescape, :escape, :shelljoin, :join
end
