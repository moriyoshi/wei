module Forwardable
  VERSION = "1.3.3"

  def instance_delegate(hash)
    hash.each do |methods, accessor|
      methods = [methods] unless methods.__native_respond_to?(:each)
      methods.each { |m| def_instance_delegator(accessor, m) }
    end
  end

  def def_instance_delegators(accessor, *methods)
    methods.each do |m|
      next if m.to_s == "__send__" || m.to_s == "__id__"
      def_instance_delegator(accessor, m)
    end
  end

  def def_instance_delegator(accessor, method, ali = method)
    accessor = accessor.to_s
    method = method.to_sym
    ali = ali.to_sym
    define_method(ali) do |*args, **kw, &blk|
      target = accessor.start_with?("@") ? instance_variable_get(accessor) : instance_eval(accessor)
      kw.empty? ? target.__send__(method, *args, &blk) : target.__send__(method, *args, **kw, &blk)
    end
    ali
  end

  alias delegate instance_delegate
  alias def_delegators def_instance_delegators
  alias def_delegator def_instance_delegator
end

module SingleForwardable
  def single_delegate(hash)
    hash.each do |methods, accessor|
      methods = [methods] unless methods.__native_respond_to?(:each)
      methods.each { |m| def_single_delegator(accessor, m) }
    end
  end

  def def_single_delegators(accessor, *methods)
    methods.each { |m| def_single_delegator(accessor, m) }
  end

  def def_single_delegator(accessor, method, ali = method)
    accessor = accessor.to_s
    method = method.to_sym
    define_singleton_method(ali.to_sym) do |*args, &blk|
      target = accessor.start_with?("@") ? instance_variable_get(accessor) : instance_eval(accessor)
      target.__send__(method, *args, &blk)
    end
  end

  alias delegate single_delegate
  alias def_delegators def_single_delegators
  alias def_delegator def_single_delegator
end
