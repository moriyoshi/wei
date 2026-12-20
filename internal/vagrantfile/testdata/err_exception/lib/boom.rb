module Boom
  def self.name_for(x)
    raise KeyError, "no name for #{x.inspect}"
  end
end
