# The screen of a screen script: what the screen tools do, as methods of one
# object, and pictures that can be looked into.

class Screen
  # What goes wrong is one of these. The messages are ours or the tool's, not
  # text from the machine.
  class Error < StandardError; end
  class Timeout < Error; end
  class Gone < Error; end

  # One picture of the screen, a window or a region, kept by the daemon for
  # this script. x and y are in its own pixels (a picture taken with
  # max_size is scaled; x and y of the click methods take `shot:` and are then
  # in its pixels).
  class Shot
    attr_reader :id, :width, :height, :source_width, :source_height, :x, :y, :window

    def initialize(screen, line)
      @screen = screen
      f = line.split(" ").map { |v| v.to_i }
      @id, @width, @height, @source_width, @source_height, @x, @y, @window = f[0], f[1], f[2], f[3], f[4], f[5], f[6], f[7]
    end

    # How much smaller the picture is than what it shows.
    def scale
      @width.to_f / @source_width
    end

    # The colour at x, y as [r, g, b].
    def pixel(x, y)
      v = @screen.__op("shot.pixel", "#{@id} #{Screen.int(x)} #{Screen.int(y)}").split(" ").map { |n| n.to_i }
      v
    end

    # A block of colours: rows of [r, g, b], at most 16,000 pixels.
    def pixels(x, y, w, h)
      v = @screen.__op("shot.pixels", "#{@id} #{Screen.int(x)} #{Screen.int(y)} #{Screen.int(w)} #{Screen.int(h)}").split(" ").map { |n| n.to_i }
      rows = []
      i = 0
      h.times do
        row = []
        w.times do
          row << [v[i], v[i + 1], v[i + 2]]
          i += 3
        end
        rows << row
      end
      rows
    end

    # Where a colour is (rgb is [r, g, b] or 0xRRGGBB; tolerance is how far
    # each channel may differ): [count, points], points being the first
    # `limit` places [x, y] in reading order, count all of them.
    def find_color(rgb, tolerance: 0, region: nil, limit: 20)
      r, g, b = Screen.rgb(rgb)
      x, y, w, h = region ? region : [0, 0, @width, @height]
      text = @screen.__op("shot.find", "#{@id} #{Screen.int(tolerance)} #{Screen.int(limit)} #{Screen.int(x)} #{Screen.int(y)} #{Screen.int(w)} #{Screen.int(h)} #{r} #{g} #{b}")
      lines = text.split("\n")
      points = lines[1..-1].map { |l| l.split(" ").map { |n| n.to_i } }
      [lines[0].to_i, points]
    end

    # How many pixels have the colour.
    def count_color(rgb, tolerance: 0, region: nil)
      find_color(rgb, tolerance: tolerance, region: region, limit: 0)[0]
    end

    # The share of pixels (0.0 to 1.0) that differ from the other picture's,
    # which must be as large.
    def diff(other)
      @screen.__op("shot.diff", "#{@id} #{other.id}").to_f
    end

    # Puts the picture into the reply of the script (at most 4 pictures).
    def attach
      @screen.__op("shot.attach", @id.to_s)
      self
    end

    def inspect
      "#<Screen::Shot #{@width}x#{@height}>"
    end
  end

  # An application of the machine's menu, or a program that has windows and is
  # not in the menu (unlisted?: it has no id, only a process name). The texts
  # are the machine's.
  class App
    attr_reader :id, :name, :description, :kind, :categories, :windows, :process

    def initialize(line)
      f = line.split("\t")
      @id, @name, @description, @kind = f[0].to_s, f[1].to_s, f[2].to_s, f[3].to_s
      @categories = f[4].to_s.split(",")
      @running = f[5] == "1"
      @windows = f[6].to_s.split(",").map { |v| v.to_i }
      @unlisted = f[7] == "1"
      @process = f[8].to_s
    end

    # Whether it has a window.
    def running?
      @running
    end

    def unlisted?
      @unlisted
    end

    def inspect
      "#<Screen::App #{@unlisted ? @process : @id}#{@running ? ' running' : ''}>"
    end
  end

  # What came of starting an application or a command: outcome is "window"
  # (a window appeared: window), "existing" (no new window, an open one was
  # shown: window), "nothing" (no window in time; running? says whether the
  # program still runs), "exited" (it ended: exit_code, signal, output) or,
  # on a VM's console, "started" (it runs in the session signed in on the
  # screen, user; its window can't be seen from there: take a screenshot).
  class Opened
    attr_reader :outcome, :via, :pid, :windows, :exit_code, :signal, :output, :user

    def initialize(screen, text)
      head, rest = text.split("\n", 2)
      f = head.split("\t")
      @outcome, @via, @pid, @running, @exited, @exit_code, @signal = f[0], f[1].to_s, f[2].to_i, f[3] == "1", f[4] == "1", f[5].to_i, f[6].to_s
      @user = f[7].to_s
      count_line, rest = rest.to_s.split("\n", 2)
      lines = []
      count_line.to_i.times do
        l, rest = rest.to_s.split("\n", 2)
        lines << l
      end
      @windows = lines.map { |l| Window.new(screen, l) }
      @output = rest.to_s
    end

    # The new window (or the one that was shown), nil when there is none.
    def window
      @windows.first
    end

    def running?
      @running
    end

    def exited?
      @exited
    end

    # True when the program was started on a VM's console and still runs: its
    # window can't be seen from there (take a screenshot).
    def started?
      @outcome == "started"
    end

    def inspect
      "#<Screen::Opened #{@outcome}>"
    end
  end

  # What came of asking a window to close: outcome is "closed" (it is gone),
  # "dialog" (the program opened dialogs instead, such as "Save changes?":
  # dialogs) or "nothing" (it is still there and nothing new appeared).
  class Closed
    attr_reader :outcome, :dialogs

    def initialize(screen, text)
      lines = text.split("\n")
      @outcome = lines[0]
      @dialogs = lines[1..-1].map { |l| Window.new(screen, l) }
    end

    def closed?
      @outcome == "closed"
    end

    def inspect
      "#<Screen::Closed #{@outcome}>"
    end
  end

  # A window of a desktop. title, app_id and process are the machine's text;
  # app is the id of the menu application it belongs to (nil when the machine
  # does not know); used is the order of last use (1 the latest, nil when never
  # used); dialog_of is the id of the window it is a dialog of (nil for none).
  class Window
    attr_reader :id, :title, :x, :y, :width, :height, :maximized, :dialog_of, :used, :app_id, :app, :process

    def initialize(screen, line)
      @screen = screen
      f = line.split("\t")
      @id, @x, @y, @width, @height = f[0].to_i, f[1].to_i, f[2].to_i, f[3].to_i, f[4].to_i
      @maximized = f[5] == "1"
      @title = f[6].to_s
      @dialog_of = f[7].to_i > 0 ? f[7].to_i : nil
      @focused = f[8] == "1"
      @modal = f[9] == "1"
      @used = f[10].to_i > 0 ? f[10].to_i : nil
      @app_id = f[11].to_s
      @app = f[12].to_s == "" ? nil : f[12].to_s
      @process = f[13].to_s
    end

    # Whether it had the keyboard when the list was made.
    def focused?
      @focused
    end

    # A dialog that blocks its window.
    def modal?
      @modal
    end

    # Resizes (either may be nil); returns self with the size it really has,
    # which a program may adjust: look at width and height.
    def resize(width = nil, height = nil)
      update(@screen.__op("screen.window", "#{@id} resize #{width ? Screen.int(width) : '-'} #{height ? Screen.int(height) : '-'}"))
    end

    def move(x, y)
      update(@screen.__op("screen.window", "#{@id} move #{Screen.int(x)} #{Screen.int(y)}"))
    end

    def maximize
      update(@screen.__op("screen.window", "#{@id} maximize"))
    end

    def restore
      update(@screen.__op("screen.window", "#{@id} restore"))
    end

    # Raises the window with its dialogs and gives it the keyboard; returns the
    # window that has the keyboard then, which is an open dialog that blocks
    # this one instead of this one.
    def switch
      Window.new(@screen, @screen.__op("screen.switch", @id.to_s))
    end

    # Asks the program to close the window, as its close button does, and waits
    # up to `wait` seconds (at most 15); returns a Closed.
    def close(wait: 3)
      Closed.new(@screen, @screen.__op("screen.close_window", "#{@id} #{Screen.ms(wait, 'wait')}"))
    end

    # A picture of the window alone, even where others cover it.
    def shot(max_size: nil)
      @screen.shot(window: self, max_size: max_size)
    end

    def update(line)
      f = line.split("\t")
      @x, @y, @width, @height = f[1].to_i, f[2].to_i, f[3].to_i, f[4].to_i
      @maximized = f[5] == "1"
      self
    end
    private :update

    def inspect
      "#<Screen::Window #{@id} #{@width}x#{@height}+#{@x}+#{@y}>"
    end
  end

  def self.int(v)
    raise ArgumentError, "a whole number is needed, not #{v.inspect}" unless v.is_a?(Integer)
    v
  end

  # Seconds as the milliseconds of an operation.
  def self.ms(seconds, what)
    unless seconds.is_a?(Numeric) && seconds >= 0 && seconds <= 600
      raise ArgumentError, "#{what} must be a number of seconds from 0 to 600"
    end
    (seconds.to_f * 1000).to_i
  end

  def self.rgb(c)
    if c.is_a?(Integer)
      [(c >> 16) & 255, (c >> 8) & 255, c & 255]
    elsif c.is_a?(Array) && c.size == 3 && c.all? { |v| v.is_a?(Integer) && v >= 0 && v <= 255 }
      c
    else
      raise ArgumentError, "a colour is [r, g, b] (each 0 to 255) or 0xRRGGBB"
    end
  end

  def initialize(call)
    @call = call
  end

  # A host call; its error texts begin with a word that says which kind.
  def __op(name, input = "")
    @call.call(name, input)
  rescue RuntimeError => e
    msg = e.message
    if msg.index("ended: ") == 0
      raise Gone, msg[7..-1]
    end
    raise Error, msg
  end

  # The screen's size in pixels: [width, height].
  def size
    __op("screen.info").split(" ")[0, 2].map { |v| v.to_i }
  end

  # "desktop" or "console".
  def kind
    __op("screen.info").split(" ")[2]
  end

  # A picture: of the whole screen, a window (a Window, desktop only) or a
  # region [x, y, width, height] in screen pixels. max_size scales it down so
  # that its longest side is at most that.
  def shot(window: nil, region: nil, max_size: nil)
    wid = window ? (window.is_a?(Window) ? window.id : Screen.int(window)) : 0
    reg = region ? region.map { |v| Screen.int(v) }.join(" ") : "-"
    Shot.new(self, __op("screen.shot", "#{wid} #{max_size ? Screen.int(max_size) : 0} #{reg}"))
  end

  # The windows of a desktop, front last as the desktop reports them.
  def windows
    __op("screen.windows").split("\n").map { |l| Window.new(self, l) }
  end

  # The window used before the one in use now (what alt-tab goes to), or nil.
  def previous_window
    line = __op("screen.previous_window")
    line == "" ? nil : Window.new(self, line)
  end

  # Applications of the machine's menu and programs that have windows, found
  # by words (every word must match names, descriptions, categories and
  # keywords, in every language; nil lists them all), running ones first.
  # running: true leaves out those without a window. Returns Apps; at most
  # `limit` (default 30, at most 100).
  def apps(query = nil, running: false, limit: 30)
    Screen.int(limit)
    out = __op("screen.apps", "#{running ? 1 : 0} #{limit} #{query.to_s.gsub("\n", ' ')}")
    out.split("\n")[1..-1].map { |l| App.new(l) }
  end

  # Starts an application by its id (from apps) or a command (an array: the
  # program and its arguments; needs a token that allows terminal too), waits
  # up to `wait` seconds (default 10, at most 30) for its window, and returns an
  # Opened. The same call works on a desktop and on a VM's console (where it
  # starts the program in the session signed in on the screen and returns
  # "started": a command there starts only for the machine's own user).
  def launch(app = nil, command: nil, wait: 10)
    unless (app.nil? ? 0 : 1) + (command.nil? ? 0 : 1) == 1
      raise ArgumentError, "give an application id or command:, not both and not neither"
    end
    if command
      raise ArgumentError, "command: is an array of strings" unless command.is_a?(Array) && !command.empty?
      args = command.map { |c| c.to_s }
      raise ArgumentError, "an argument of a command can't hold a newline" if args.any? { |c| c.index("\n") }
      Opened.new(self, __op("screen.launch", "command #{ms(wait, 'wait')}\n#{args.join("\n")}"))
    else
      app = app.id if app.is_a?(App)
      raise ArgumentError, "an application id is a string without spaces" unless app.is_a?(String) && !app.empty? && app.index(" ").nil? && app.index("\n").nil?
      Opened.new(self, __op("screen.launch", "app #{ms(wait, 'wait')} #{app}"))
    end
  end

  # Input. x and y are screen pixels, or the pixels of shot: when it is given.
  def move(x, y, shot: nil)
    __op("screen.move", "#{Screen.int(x)} #{Screen.int(y)} #{shot ? shot.id : 0}")
    nil
  end

  def click(x, y, button: :left, shot: nil)
    __op("screen.click", "#{Screen.int(x)} #{Screen.int(y)} #{button} #{shot ? shot.id : 0}")
    nil
  end

  def double_click(x, y, button: :left, shot: nil)
    __op("screen.double_click", "#{Screen.int(x)} #{Screen.int(y)} #{button} #{shot ? shot.id : 0}")
    nil
  end

  def drag(x, y, to_x, to_y, button: :left, shot: nil)
    __op("screen.drag", "#{Screen.int(x)} #{Screen.int(y)} #{Screen.int(to_x)} #{Screen.int(to_y)} #{button} #{shot ? shot.id : 0}")
    nil
  end

  # Turns the wheel at x, y: positive steps scroll down.
  def wheel(x, y, amount, shot: nil)
    __op("screen.wheel", "#{Screen.int(x)} #{Screen.int(y)} #{Screen.int(amount)} #{shot ? shot.id : 0}")
    nil
  end

  def type(text)
    __op("screen.type", text.to_s)
    nil
  end

  def keys(*names)
    names = names.flatten.map { |n| n.to_s }
    raise ArgumentError, "keys needs at least one key name" if names.empty?
    __op("screen.keys", names.join("\n"))
    nil
  end

  # Waits until the screen has not changed for `quiet` seconds, at most
  # `timeout`; true when it did settle, false when it kept changing.
  def wait_still(quiet = 0.3, timeout: 5)
    __op("screen.wait_still", "#{ms(quiet, 'quiet')} #{ms(timeout, 'timeout')}") == "still"
  end

  # Waits until the screen changes (from now), at most `timeout` seconds;
  # true when it changed.
  def wait_change(timeout: 5)
    __op("screen.wait_change", ms(timeout, "timeout").to_s) == "changed"
  end

  # A picture of the whole screen with the colour searched in it:
  # [count, points], see Shot#find_color.
  def find_color(rgb, tolerance: 0, region: nil, limit: 20)
    shot.find_color(rgb, tolerance: tolerance, region: region, limit: limit)
  end

  # The scrollbars of a window (or of the whole screen): a list of hashes with
  # :direction ("vertical" or "horizontal"), :track and :thumb as [x, y, w, h]
  # in screen pixels, :position (0.0 to 1.0, or nil), :visible (the share of
  # the content that shows, or nil) and :certainty (0.0 to 1.0).
  def scrollbars(window: nil)
    wid = window ? (window.is_a?(Window) ? window.id : Screen.int(window)) : 0
    __op("screen.scrollbars", wid.to_s).split("\n").map do |l|
      f = l.split(" ")
      {
        direction: f[0], track: f[1, 4].map { |v| v.to_i }, thumb: f[5, 4].map { |v| v.to_i },
        position: f[9] == "-" ? nil : f[9].to_f, visible: f[10] == "-" ? nil : f[10].to_f, certainty: f[11].to_f
      }
    end
  end

  # The text on the clipboard (selection: :clipboard, what ctrl-v pastes) or on
  # the primary selection (selection: :primary), or nil when there is none: it is
  # empty, or holds a picture or files. Text is at most 1 MiB; max: (in bytes) cuts it
  # sooner, at a character, and a clipboard of more than 1 MiB raises an error when no
  # max: is given. A program that marked it private (a password), one that does not
  # answer in time, and text that is not UTF-8 raise an error. The text is the
  # machine's: never run it. A person can see that the clipboard was read.
  def clipboard(selection: :clipboard, max: nil)
    r = __op("screen.clipboard", "#{clip_selection(selection)} #{max ? Screen.int(max) : 0}")
    kind, text = r.split("\n", 2)
    case kind
    when "text" then text.to_s
    when "unbounded" then raise Error, "the clipboard holds more than 1 MiB: pass max: to take the first part"
    when "empty", "picture", "files", "other", "gone" then nil
    when "private" then raise Error, "the clipboard is marked private by the program that copied it (a password, for example): it is not read"
    when "no_reply" then raise Error, "the program that owns the clipboard did not answer in time"
    when "bad_text" then raise Error, "the clipboard holds bytes that are not text (not valid UTF-8)"
    else raise Error, "the machine answered the clipboard with something unknown"
    end
  end

  # What the clipboard holds, without its content: "text", "empty", "picture",
  # "files", "other", "private", "no_reply", "gone" or "bad_text".
  def clipboard_kind(selection: :clipboard)
    __op("screen.clipboard", "#{clip_selection(selection)} 1").split("\n", 2)[0].sub("unbounded", "text")
  end

  # Puts text on the clipboard (at most 1 MiB; it replaces what was there) and stays
  # there until something replaces it. Paste it into a program with
  # screen.keys("ctrl-v") (ctrl-shift-v in a terminal).
  def clipboard=(text)
    set_clipboard(text)
  end

  def set_clipboard(text, selection: :clipboard)
    __op("screen.set_clipboard", "#{clip_selection(selection)}\n#{text}")
    text
  end

  # Empties the clipboard.
  def clear_clipboard(selection: :clipboard)
    __op("screen.clear_clipboard", clip_selection(selection))
    nil
  end

  def sleep(seconds)
    __op("sleep", ms(seconds, "sleep").to_s)
    seconds
  end

  private

  def clip_selection(selection)
    s = selection.to_s
    raise ArgumentError, "selection must be :clipboard or :primary" unless s == "clipboard" || s == "primary"
    s
  end

  def ms(seconds, what)
    Screen.ms(seconds, what)
  end
end

__screen = Screen.new(__call)
Kernel.__send__(:define_method, :screen) { __screen }
Kernel.__send__(:define_method, :sleep) { |s| __screen.sleep(s) }

