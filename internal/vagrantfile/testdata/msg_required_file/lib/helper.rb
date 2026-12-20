module Helper
  SIZES = { "s" => 1 }.freeze
  def self.size_for(name)
    SIZES.fetch(name) { raise KeyError, "no size #{name}" }
  end
end
