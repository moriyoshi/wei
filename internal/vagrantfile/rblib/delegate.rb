class Delegator
  def initialize(obj)
    __setobj__(obj)
  end

  def method_missing(m, *args, **kw, &blk)
    target = __getobj__
    if target.__native_respond_to?(m)
      kw.empty? ? target.__send__(m, *args, &blk) : target.__send__(m, *args, **kw, &blk)
    else
      super
    end
  end

  def respond_to_missing?(m, include_private = false)
    __getobj__.__native_respond_to?(m, include_private)
  end

  def respond_to?(m, include_private = false)
    super || __getobj__.__native_respond_to?(m, include_private)
  end

  # Methods that every object has, which are the target's to answer.
  %i[to_s inspect == != eql? hash <=> === =~ !~ to_a to_h to_proc].each do |m|
    define_method(m) do |*a, &b|
      __getobj__.__send__(m, *a, &b)
    end
  end

  def !
    !__getobj__
  end

  def ==(obj)
    return true if obj.equal?(self)
    __getobj__ == obj
  end
end

class SimpleDelegator < Delegator
  def __getobj__
    @delegate_sd_obj
  end

  def __setobj__(obj)
    @delegate_sd_obj = obj
  end
end

def DelegateClass(superclass)
  klass = Class.new(Delegator)
  klass.class_eval do
    def __getobj__
      @delegate_dc_obj
    end

    def __setobj__(obj)
      @delegate_dc_obj = obj
    end
  end
  klass
end
