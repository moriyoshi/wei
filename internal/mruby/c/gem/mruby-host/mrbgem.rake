MRuby::Gem::Specification.new('mruby-host') do |spec|
  spec.license = 'MIT'
  spec.author  = 'wei'
  spec.summary = 'one call to the Go program that embeds mruby, and the program that runs what it hands over'
  spec.bins = %w(host)
  spec.add_dependency('mruby-compiler', core: 'mruby-compiler')
end
