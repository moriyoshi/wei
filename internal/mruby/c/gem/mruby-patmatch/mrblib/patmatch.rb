# The Ruby side of pattern matching. The compiler (c/patmatch.inc.c) turns `case/in`, `=>` and `in`
# into jumps and calls of these methods on self; they are private methods of Kernel, with names
# that a program does not use. Each answers true/false (or the value asked for, nil for "no") and
# says why a pattern did not match in $__pm_why, for the message of NoMatchingPatternError.

class NoMatchingPatternKeyError < NoMatchingPatternError
  def initialize(message = nil, **opts)
    message.nil? ? super() : super(message)
    @__matchee = opts[:matchee] if opts.key?(:matchee)
    @__key = opts[:key] if opts.key?(:key)
    @__has_matchee = opts.key?(:matchee)
    @__has_key = opts.key?(:key)
  end

  def matchee
    raise ArgumentError, "no matchee is available" unless @__has_matchee
    @__matchee
  end

  def key
    raise ArgumentError, "no key is available" unless @__has_key
    @__key
  end
end

module Kernel
  $__pm_why = nil

  private

  # PATTERN === VALUE
  def __pm_eqq(pat, v)
    r = pat === v
    $__pm_why = [:eqq, pat, v] unless r
    r
  end

  # The array that VALUE deconstructs to when it has N elements (at least N with REST), else nil.
  # CACHE is an array that remembers the answer for the subject of a case.
  def __pm_arr(v, n, rest, cache)
    unless v.respond_to?(:deconstruct)
      $__pm_why = [:nodc, v]
      return nil
    end
    if cache && !cache.empty?
      a = cache[0]
    else
      a = v.deconstruct
      raise TypeError, "deconstruct must return Array" unless Array === a
      cache << a if cache
    end
    if rest ? a.size >= n : a.size == n
      a
    else
      $__pm_why = [:len, a, n, rest]
      nil
    end
  end

  def __pm_slice(a, pre, post)
    a[pre, a.size - pre - post]
  end

  def __pm_pre(a, i)
    a[0, i]
  end

  def __pm_post(a, i)
    a[i, a.size - i]
  end

  def __pm_findfail(a)
    $__pm_why = [:find, a]
    nil
  end

  # The hash that VALUE deconstructs to, for KEYS (nil: all of them), else nil.
  def __pm_hash(v, keys)
    unless v.respond_to?(:deconstruct_keys)
      $__pm_why = [:nodk, v]
      return nil
    end
    h = v.deconstruct_keys(keys)
    raise TypeError, "deconstruct_keys must return Hash" unless Hash === h
    h
  end

  def __pm_key(h, k)
    return true if h.key?(k)
    $__pm_why = [:key, h, k]
    false
  end

  def __pm_dup(h)
    h.dup
  end

  # the hash is what is left of the one deconstructed: it has to be empty for **nil
  def __pm_nilrest(r)
    return true if r.empty?
    $__pm_why = [:rest, r]
    false
  end

  def __pm_empty(h)
    return true if h.empty?
    $__pm_why = [:notempty, h]
    false
  end

  def __pm_guard(cond, unless_)
    ok = unless_ ? !cond : cond
    $__pm_why = [:guard] unless ok
    ok
  end

  # No pattern matched. A case with one `in` and no else, and `=>`, say why.
  def __pm_nomatch(v, single)
    w = $__pm_why
    $__pm_why = nil
    msg = v.inspect
    if single && w
      case w[0]
      when :eqq then msg += ": #{w[1].inspect} === #{w[2].inspect} does not return true"
      when :nodc then msg += ": #{w[1].inspect} does not respond to #deconstruct"
      when :nodk then msg += ": #{w[1].inspect} does not respond to #deconstruct_keys"
      when :len then msg += ": #{w[1].inspect} length mismatch (given #{w[1].size}, expected #{w[2]}#{w[3] ? '+' : ''})"
      when :find then msg += ": #{w[1].inspect} does not match to find pattern"
      when :rest then msg += ": rest of #{w[1].inspect} is not empty"
      when :notempty then msg += ": #{w[1].inspect} is not empty"
      when :guard then msg += ": guard clause does not return true"
      when :key
        raise NoMatchingPatternKeyError.new("#{msg}: key not found: #{w[2].inspect}", matchee: w[1], key: w[2])
      end
    end
    raise NoMatchingPatternError, msg
  end
end

# mruby's Struct and Data have no #deconstruct and #deconstruct_keys. Keys that are not members
# end the answer, as in Ruby (so does a longer list than there are members).
module Kernel
  private

  def __pm_dkeys(keys, names, vals)
    h = {}
    if keys.nil?
      names.each_with_index { |n, i| h[n] = vals[i] }
      return h
    end
    raise TypeError, "wrong argument type #{keys.class} (expected Array or nil)" unless Array === keys
    return h if keys.size > names.size
    keys.each do |k|
      i = case k
          when Symbol then names.index(k)
          when String then names.index(k.to_sym)
          when Integer then (k >= -names.size && k < names.size) ? k : nil
          end
      return h unless i
      h[k] = vals[i]
    end
    h
  end
end

class Struct
  def deconstruct
    to_a
  end

  def deconstruct_keys(keys)
    __pm_dkeys(keys, members, to_a)
  end
end

class Data
  def deconstruct
    to_h.values
  end

  def deconstruct_keys(keys)
    h = to_h
    __pm_dkeys(keys, members, h.values)
  end
end
