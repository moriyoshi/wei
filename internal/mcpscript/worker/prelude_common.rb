# The prelude of terminal scripts: it gives the script its terminal and takes
# everything else away. It runs in the script's own process, before the
# script, as a unit of its own.
#
# What a script may use is decided three times. The engine is WebAssembly
# with no host functions but one (Host, below, which this prelude takes out of
# reach), so it has no files, network, environment or commands of its own. The
# process around it confines itself before it reads the script (see
# seccomp_linux.go): no inherited descriptors, no capabilities, Landlock with no
# rules, and a system call allow list that has no open, no socket, no exec and
# no way to reach another process. Under the shipped service unit it still runs
# as the daemon's user (the unit gives no CAP_SETUID), so the allow list, not
# the user, is what keeps it from root's files. And what is left of Ruby here is
# cut to the list in surface.txt of this package's tests, which a test compares
# with everything a script can reach.
#
# Written from Ruby's documentation.

# Shared by both kinds of script: the one door to the host, and result.
__call = Host.method(:call)

# result gives the script's answer (a String as it is, anything else inspected);
# the last call wins.
Kernel.__send__(:define_method, :result) do |v|
  __call.call("result", v.is_a?(String) ? v : v.inspect)
  v
end

