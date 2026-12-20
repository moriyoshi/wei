class OpenStruct
  def initialize(hash = nil)
    @table = {}
    if hash
      hash.each_pair { |k, v| @table[k.to_sym] = v }
    end
  end

  def [](name)
    @table[name.to_sym]
  end

  def []=(name, value)
    @table[name.to_sym] = value
  end

  def to_h(&blk)
    blk ? @table.to_h(&blk) : @table.dup
  end

  def each_pair(&blk)
    return @table.each_pair unless blk
    @table.each_pair(&blk)
    self
  end

  def respond_to_missing?(name, include_private = false)
    n = name.to_s.chomp("=").to_sym
    @table.key?(n) || super
  end

  def method_missing(name, *args)
    n = name.to_s
    if n.end_with?("=")
      raise ArgumentError, "wrong number of arguments (given #{args.size}, expected 1)" if args.size != 1
      @table[n.chomp("=").to_sym] = args[0]
    elsif args.empty?
      @table[name.to_sym]
    else
      raise NoMethodError, "undefined method '#{name}' for an instance of OpenStruct"
    end
  end

  def dig(name, *rest)
    v = @table[name.to_sym]
    rest.empty? || v.nil? ? v : v.dig(*rest)
  end

  def delete_field(name)
    sym = name.to_sym
    if @table.key?(sym)
      @table.delete(sym)
    elsif block_given?
      yield
    else
      raise NameError, "no field '#{sym}' in #{inspect}"
    end
  end

  def ==(other)
    other.is_a?(OpenStruct) && to_h == other.to_h
  end

  def eql?(other)
    other.is_a?(OpenStruct) && to_h.eql?(other.to_h)
  end

  def hash
    @table.hash
  end

  def inspect
    return "#<#{self.class}>" if @table.empty?
    "#<#{self.class} " + @table.map { |k, v| "#{k}=#{v.inspect}" }.join(", ") + ">"
  end
  alias to_s inspect

  def freeze
    @table.freeze
    super
  end
end
