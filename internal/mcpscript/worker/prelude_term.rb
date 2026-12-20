class Term
  # What goes wrong with a terminal is one of these. Texts that came from the
  # machine are never in a message of these classes.
  class Error < StandardError; end
  class Timeout < Error; end
  class Gone < Error; end
  class TakenOver < Error; end

  def initialize(call)
    @call = call
    # Before the first send, a wait looks at all the terminal has written
    # (what is left of it: the last megabyte).
    @mark = 0
  end

  # The error text of a failed host call starts with a word that says which.
  def op(name, input = "")
    @call.call(name, input)
  rescue RuntimeError => e
    msg = e.message
    case msg
    when /\Ataken_over: /
      raise TakenOver, msg.sub(/\Ataken_over: /, "")
    when /\Aended: /
      raise Gone, msg.sub(/\Aended: /, "")
    else
      raise Error, msg
    end
  end
  private :op

  # Types text. A newline is Enter. What the text causes is what the next wait
  # looks at.
  def send(text)
    text = text.to_s
    @mark = op("term.position").to_i
    op("term.send", text)
    nil
  end
  alias_method :type, :send

  # Runs a command: types it, waits for the prompt and returns what the
  # command printed (without the line the terminal echoed and without the
  # prompt). The prompt is a Regexp for the end of the output; the default
  # matches a last line that ends in "$ ", "# " or "% ". Raises like wait.
  def run(command, prompt: /^[^\n]*[$#%] \z/, timeout: 30)
    command = command.to_s.chomp
    send(command + "\n")
    text = wait(prompt, timeout: timeout).pre_match.gsub("\r\n", "\n").gsub("\r", "\n")
    i = text.index("\n")
    text = text[(i + 1)..-1] if i && text[0, i].strip == command.strip
    text
  end

  # Presses named keys: "enter", "ctrl-c", "up", "tab", "escape", "f5" ...
  def keys(*names)
    names = names.flatten.map { |n| n.to_s }
    raise ArgumentError, "keys needs at least one key name" if names.empty?
    @mark = op("term.position").to_i
    op("term.keys", names.join("\n"))
    nil
  end
  alias_method :key, :keys

  # The output since the mark (at first, all there is), as the plain text a person would read (colours
  # and cursor movement are gone), without moving the mark.
  def output
    fetch[0]
  end

  # Where the mark is now: the start of what output and wait look at.
  def mark!
    @mark = op("term.position").to_i
    nil
  end

  # What the screen shows now: the rows of text, one per line.
  def screen
    op("term.screen")
  end

  # Waits until the output after the mark matches pattern (a Regexp or a
  # String), up to timeout seconds. Returns the MatchData; the mark moves to
  # the end of the match, so that the next wait starts after it. A match is
  # looked for in all of the text since the mark, not only in what is new.
  # Raises Term::Timeout, Term::Gone when the shell has ended without the
  # pattern appearing.
  def wait(pattern, timeout: 30)
    re = pattern.is_a?(Regexp) ? pattern : Regexp.new(Regexp.escape(pattern.to_s))
    deadline = clock + ms(timeout, "timeout")
    loop do
      text, at = fetch
      m = re.match(text)
      if m
        @mark = op("term.consume", "#{@mark} #{m.end(0)}").to_i
        return m
      end
      left = deadline - clock
      if left <= 0
        raise Timeout, "no match for #{pattern.inspect} within #{timeout} s"
      end
      status = op("term.wait_output", "#{at} #{[left, 1000].min}")
      if status == "ended"
        # What the shell wrote last may match.
        text, at = fetch
        m = re.match(text)
        if m
          @mark = op("term.consume", "#{@mark} #{m.end(0)}").to_i
          return m
        end
        raise Gone, "the terminal ended without a match for #{pattern.inspect}"
      end
    end
  end
  alias_method :wait_for, :wait

  # Waits until the shell has written nothing for `quiet` seconds, up to
  # timeout. Returns true when it went quiet and raises Term::Timeout if it
  # did not. The mark moves to the end of the output.
  def wait_silence(quiet = 0.5, timeout: 30)
    left = ms(timeout, "timeout")
    r = op("term.wait_silence", "#{[ms(quiet, "quiet"), 1].max} #{left}")
    raise Timeout, "the terminal did not go quiet for #{quiet} s within #{timeout} s" if r == "timeout"
    raise Gone, "the terminal ended" if r == "ended"
    @mark = op("term.position").to_i
    true
  end
  alias_method :wait_quiet, :wait_silence

  # False when the shell has ended.
  def alive?
    op("term.alive") == "1"
  end

  # The exit status of the shell, or nil while it runs.
  def exit_status
    s = op("term.status")
    s.empty? ? nil : s.to_i
  end

  def sleep(seconds)
    op("sleep", ms(seconds, "sleep").to_s)
    seconds
  end

  private

  # Seconds as milliseconds; a time must be from 0 to 600 seconds.
  def ms(seconds, what)
    unless seconds.is_a?(Numeric) && seconds >= 0 && seconds <= 600
      raise ArgumentError, "#{what} must be a number of seconds from 0 to 600"
    end
    (seconds.to_f * 1000).to_i
  end

  def clock
    op("clock").to_i
  end

  # The plain text since the mark, and the position it ends at.
  def fetch
    r = op("term.peek", @mark.to_s)
    nl = r.index("\n")
    at = r[0, nl].to_i
    [r[(nl + 1)..-1], at]
  end
end

# The terminal, and a sleep that checks it.
__term = Term.new(__call)
Kernel.__send__(:define_method, :term) { __term }
Kernel.__send__(:define_method, :sleep) { |s| __term.sleep(s) }

