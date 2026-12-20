module Singleton
  def self.included(klass)
    super
    klass.extend(ClassMethods)
    klass.__singleton_lock
  end

  module ClassMethods
    def __singleton_lock
      class << self
        def new(*)
          raise NoMethodError, "private method 'new' called for class #{self}"
        end
      end
    end

    def instance
      @singleton__instance__ ||= begin
        o = allocate
        o.__send__(:initialize)
        o
      end
    end

    def inherited(sub)
      super
      sub.instance_variable_set(:@singleton__instance__, nil)
      sub.__singleton_lock
    end
  end

  def clone
    raise TypeError, "can't clone instance of singleton #{self.class}"
  end

  def dup
    raise TypeError, "can't dup instance of singleton #{self.class}"
  end
end
