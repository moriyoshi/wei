# The Vagrantfile evaluator of wei. Embedded in the Go package
# and run by the host's Ruby (2.7 to 4.x), with the Ruby standard library only.
#
# It provides Vagrant's configuration API, written from Vagrant's public
# documentation. It records what the Vagrantfile asks for; it decides nothing
# and runs nothing. Go reads the result from file descriptor 3, as JSON.
#
# Evaluation order, as for Vagrant: the file is loaded first, which queues the
# Vagrant.configure blocks; then those run in order against one outer scope;
# then every config.vm.define block runs against the scope of its machine;
# then provider blocks run. A machine's settings are the outer settings
# followed by its own, then the provider overrides (outside in).

module WeiLoader
  SELF = "<wei loader>".freeze
  COMPAT_VERSION = "2.4.9".freeze   # what Vagrant::VERSION says
  COMPAT_LEVEL = "2.4".freeze

  # ------------------------------------------------------------------ utilities

  module U
    module_function

    ESC = { "\"" => "\\\"", "\\" => "\\\\", "\n" => "\\n", "\r" => "\\r", "\t" => "\\t",
            "\b" => "\\b", "\f" => "\\f" }.freeze

    # A String that is valid UTF-8, whatever it was before.
    def u8(s)
      s = s.to_s
      if s.encoding != Encoding::UTF_8
        if s.encoding == Encoding::ASCII_8BIT || s.encoding == Encoding::US_ASCII
          s = s.dup.force_encoding(Encoding::UTF_8)
        else
          begin
            s = s.encode(Encoding::UTF_8, invalid: :replace, undef: :replace)
          rescue StandardError
            s = s.dup.force_encoding(Encoding::UTF_8)
          end
        end
      end
      s.valid_encoding? ? s : s.scrub("�")
    end

    @unrep = []

    # Classes of the values that plain could not represent (procs and so on).
    def unrep
      @unrep
    end

    # Turns a Ruby value into plain data (nil, booleans, numbers, strings, arrays
    # and hashes with string keys).
    def plain(v)
      case v
      when nil, true, false, Integer then v
      when Float then v.finite? ? v : v.to_s
      when String then u8(v)
      when Symbol then u8(v.to_s)
      when Array then v.map { |x| plain(x) }
      when Hash
        h = {}
        v.each { |k, x| h[u8(k.to_s)] = plain(x) }
        h
      when Range then u8(v.to_s)
      when Regexp then u8(v.inspect)
      when Proc, Method, UnboundMethod
        @unrep << v.class.name
        nil
      else
        if v.is_a?(Enumerable) && !v.is_a?(Struct)
          v.to_a.map { |x| plain(x) }
        else
          u8(v.to_s)
        end
      end
    end

    def jstr(s)
      '"' + u8(s).gsub(/["\\\x00-\x1f]/) { |c| ESC[c] || format("\\u%04x", c.ord) } + '"'
    end

    def json(v)
      case v
      when nil then "null"
      when true then "true"
      when false then "false"
      when Integer then v.to_s
      when Float then v.finite? ? v.to_s : "null"
      when String, Symbol then jstr(v.to_s)
      when Array then "[" + v.map { |x| json(x) }.join(",") + "]"
      when Hash then "{" + v.map { |k, x| jstr(k.to_s) + ":" + json(x) }.join(",") + "}"
      else jstr(v.to_s)
      end
    end

    # The first stack frame that belongs to the user: [file, line].
    def user_loc
      caller_locations(1, 150).each do |l|
        p = l.path
        next if p.nil? || p == SELF || p.start_with?("<internal:") || p.start_with?("(eval")
        return [u8(p), l.lineno]
      end
      [Loader.vagrantfile, 0]
    end

    def levenshtein(a, b)
      d = (0..b.size).to_a
      a.each_char.with_index(1) do |ca, i|
        prev = d[0]
        d[0] = i
        b.each_char.with_index(1) do |cb, j|
          tmp = d[j]
          d[j] = [d[j] + 1, d[j - 1] + 1, prev + (ca == cb ? 0 : 1)].min
          prev = tmp
        end
      end
      d[b.size]
    end

    def suggest(name, candidates, limit = 2)
      best = candidates.map { |c| [levenshtein(name, c), c] }.min
      best && best[0] <= limit ? best[1] : nil
    end

    # "2GB", "512M", 2048 -> bytes. A bare number is in default_unit.
    UNITS = { "" => nil, "b" => 1, "k" => 1024, "kb" => 1024, "kib" => 1024,
              "m" => 1024**2, "mb" => 1024**2, "mib" => 1024**2,
              "g" => 1024**3, "gb" => 1024**3, "gib" => 1024**3,
              "t" => 1024**4, "tb" => 1024**4, "tib" => 1024**4 }.freeze

    def bytes(v, default_unit)
      case v
      when Integer then v * default_unit
      when Float then (v * default_unit).ceil
      when String, Symbol
        m = v.to_s.strip.match(/\A(\d+(?:\.\d+)?)\s*([A-Za-z]*)\z/)
        return nil unless m
        return nil unless UNITS.key?(m[2].downcase)
        unit = UNITS[m[2].downcase] || default_unit
        (m[1].include?(".") ? (m[1].to_f * unit).ceil : m[1].to_i * unit)
      end
    end

    def int(v)
      case v
      when Integer then v
      when Float then v == v.floor ? v.to_i : nil
      when String then v.strip =~ /\A-?\d+\z/ ? v.strip.to_i : nil
      end
    end

    def str(v)
      case v
      when String then u8(v)
      when Symbol then u8(v.to_s)
      else
        defined?(Pathname) && v.is_a?(::Pathname) ? u8(v.to_s) : nil
      end
    end
  end

  # ---------------------------------------------------------------- diagnostics

  module Diag
    @problems = []
    @warnings = []
    @seen = {}

    class << self
      attr_reader :problems, :warnings

      def problem(setting, message, loc = nil)
        add(@problems, "p", setting, message, loc)
      end

      def warning(setting, message, loc = nil)
        add(@warnings, "w", setting, message, loc)
      end

      def sorted(list)
        list.each_with_index.sort_by { |x, i| [x["file"], x["line"], i] }.map(&:first)
      end

      private

      def add(list, tag, setting, message, loc)
        loc ||= U.user_loc
        key = [tag, loc[0], loc[1], setting, message]
        return if @seen[key]
        @seen[key] = true
        list << { "file" => loc[0], "line" => loc[1], "setting" => U.u8(setting), "message" => U.u8(message) }
      end
    end
  end

  # What Vagrant documents under config.vm, config.ssh and so on, that incus
  # cannot honour. Using any of them is a Problem.
  VM_UNSUPPORTED = %w[
    allow_fstab_modification allow_hosts_modification allowed_synced_folder_types
    base_mac base_address box_download_ca_cert box_download_ca_path box_download_client_cert
    box_download_disable_ssl_revoke_best_effort box_download_insecure
    box_download_location_trusted box_download_options cloud_init cloud_init_first_boot_only
    graceful_halt_timeout ignore_box_vagrantfile usable_port_range
  ].freeze
  VM_SUPPORTED = %w[
    box box_url box_version box_checksum box_checksum_type box_download_checksum
    box_download_checksum_type box_check_update box_architecture hostname boot_timeout
    post_up_message communicator guest
  ].freeze
  VM_METHODS = %w[define network synced_folder provision provider disk].freeze

  SSH_SUPPORTED = %w[username forward_agent forward_x11 shell extra_args].freeze
  SSH_UNSUPPORTED = %w[
    compression connect_retries connect_retry_delay connect_timeout config
    disable_deprecated_algorithms dsa_authentication export_command_template forward_env
    guest_port host insert_key keep_alive keys_only key_type paranoid password port
    private_key_path proxy_command pty remote_user sudo_command verify_host_key
  ].freeze

  CORE_TOP = %w[vm ssh winrm winssh vagrant nfs trigger push tailnet tailscale].freeze
  KNOWN_PLUGIN_TOP = %w[
    hostmanager vbguest proxy cache cachier disksize env berkshelf omnibus scp notify_forwards
    aws azure digitalocean google libvirt vmware_fusion vmware_workstation lxc docker
    ansible_local hostsupdater share timezone
  ].freeze

  KNOWN_PROVIDERS = %w[
    virtualbox vmware vmware_desktop vmware_fusion vmware_workstation vmware_esxi libvirt
    lxc hyperv parallels docker podman qemu kvm xen aws azure digitalocean google
  ].freeze
  # Providers whose cpus and memory settings are read when there is no incus block.
  CPU_MEM_PROVIDERS = %w[virtualbox vmware_desktop vmware_fusion vmware_workstation libvirt lxc hyperv parallels].freeze

  # ------------------------------------------------------------------ recorders

  # Base of the objects a Vagrantfile talks to. Unknown methods never raise
  # by themselves: subclasses decide whether they are a Problem.
  class Recorder
    def initialize(scope)
      @scope = scope
    end

    def respond_to_missing?(*)
      false
    end

    def inspect
      "#<#{self.class.name.split('::').last}>"
    end

    private

    def problem(setting, msg, loc = nil)
      @scope.problem(setting, msg, loc)
    end

    def warning(setting, msg, loc = nil)
      @scope.warning(setting, msg, loc)
    end

    def implicit_conversion?(n)
      n.start_with?("to_")
    end

    # A value for a typed setting, or nil (with a Problem).
    def want_str(setting, v)
      return v if v.nil?
      s = U.str(v)
      problem(setting, "expected a string, got #{v.class}") if s.nil?
      s
    end

    def want_int(setting, v)
      return v if v.nil?
      i = U.int(v)
      problem(setting, "expected a whole number, got #{v.inspect}") if i.nil?
      i
    end

    def want_bool(setting, v)
      return v if v.nil? || v == true || v == false
      problem(setting, "expected true or false, got #{v.inspect}")
      nil
    end

    def want_strs(setting, v)
      return nil if v.nil?
      list = v.is_a?(Array) ? v.flatten : [v]
      out = list.map { |x| U.str(x) }
      if out.any?(&:nil?)
        problem(setting, "expected a string or a list of strings")
        return nil
      end
      out
    end

    def plain_value(setting, v)
      U.unrep.clear
      r = U.plain(v)
      U.unrep.uniq.each { |c| problem(setting, "a #{c} can't be represented in the result and is dropped") }
      r
    end

    # An option hash, checked against the allowed names. Returns the plain
    # hash with string keys. Options of other providers (prefix__name) produce
    # one Warning each; names in extra_ok_re are kept; anything else is a Problem.
    def check_options(setting, opts, allowed, extra_ok_re = nil)
      out = {}
      opts.each do |k, v|
        k = k.to_s
        if allowed.include?(k) || (extra_ok_re && extra_ok_re =~ k)
          out[k] = v
        elsif (m = k.match(/\A([a-z0-9_]+?)__/)) && KNOWN_PROVIDERS.include?(m[1])
          warning("#{setting} #{k}", "an option for provider #{m[1]}; it has no effect with incus")
        else
          hint = U.suggest(k, allowed)
          problem("#{setting} #{k}", "unknown or unsupported option #{k}#{hint ? " (did you mean #{hint}?)" : ""}")
        end
      end
      out
    end
  end

  # config.vm
  class VMProxy < Recorder
    def initialize(scope)
      super
      @values = {}
    end

    def method_missing(name, *args, &blk)
      n = name.to_s
      return super if implicit_conversion?(n)
      if n.end_with?("=") && !n.end_with?("==")
        assign(n.chomp("="), args[0])
        args[0]
      elsif args.empty? && blk.nil?
        @values[n]
      else
        unknown(n)
        nil
      end
    end

    def networks
      @scope.ops.select { |o| o.kind == :network }.map { |o| [o.value["kind"].to_sym, o.value] }
    end

    def provisioners
      @scope.ops.select { |o| o.kind == :provision }.map { |o| o.value }
    end

    def synced_folders
      h = {}
      @scope.ops.select { |o| o.kind == :folder }.each { |o| h[o.value["guest"]] = o.value }
      h
    end

    def define(name, *args, &blk)
      @scope.define_machine(name, args, blk)
    end

    def provider(name, *_args, &blk)
      @scope.add_provider(name, blk)
    end

    # config.vm.network "forwarded_port", guest: 80, host: 8080
    def network(kind, *args)
      opts = args.last.is_a?(Hash) ? args.last : {}
      loc = U.user_loc
      kind = kind.to_s
      case kind
      when "forwarded_port"
        setting = "config.vm.network forwarded_port"
        o = check_options(setting, opts, %w[guest host guest_ip host_ip protocol auto_correct id])
        n = { "kind" => kind, "line" => loc[1] }
        guest = U.int(o["guest"])
        host = U.int(o["host"])
        if guest.nil? || host.nil?
          problem(setting, "guest and host are required, and must be numbers", loc)
          return nil
        end
        n["guest"] = guest
        n["host"] = host
        proto = o.key?("protocol") ? U.str(o["protocol"]) : nil
        if proto && !%w[tcp udp].include?(proto)
          problem(setting, "protocol must be \"tcp\" or \"udp\", got #{proto.inspect}", loc)
        end
        n["protocol"] = proto
        n["host_ip"] = want_str("#{setting} host_ip", o["host_ip"])
        n["guest_ip"] = want_str("#{setting} guest_ip", o["guest_ip"])
        n["id"] = want_str("#{setting} id", o["id"])
        n["auto_correct"] = o["auto_correct"] ? true : false
        @scope.add(:network, nil, n, loc)
      when "private_network"
        setting = "config.vm.network private_network"
        o = check_options(setting, opts, %w[ip netmask type auto_config])
        n = { "kind" => kind, "line" => loc[1] }
        type = want_str("#{setting} type", o["type"])
        if type && !%w[dhcp static].include?(type)
          problem(setting, "type must be \"dhcp\" (or omitted with ip:), got #{type.inspect}", loc)
        end
        ip = want_str("#{setting} ip", o["ip"])
        n["ip"] = type == "dhcp" ? "" : ip.to_s
        nm = o["netmask"]
        n["netmask"] = nm.nil? ? "" : U.u8(nm.to_s)
        n["auto_config"] = want_bool("#{setting} auto_config", o["auto_config"])
        n["id"] = nil
        @scope.add(:network, nil, n, loc)
      when "public_network"
        problem("config.vm.network public_network",
                "bridged networking (public_network) is not supported by wei", loc)
      else
        problem("config.vm.network #{kind}", "network type #{kind.inspect} is not supported; " \
                "use forwarded_port or private_network", loc)
      end
      nil
    end

    # config.vm.synced_folder "../data", "/vagrant_data", create: true
    def synced_folder(host = nil, guest = nil, opts = nil, *_rest)
      loc = U.user_loc
      if opts.nil? && guest.is_a?(Hash)
        opts = guest
        guest = nil
      end
      opts ||= {}
      setting = "config.vm.synced_folder"
      h = U.str(host)
      g = U.str(guest)
      if h.nil? || g.nil?
        problem(setting, "needs a host path and a guest path", loc)
        return nil
      end
      o = check_options("#{setting} #{g}", opts,
                        %w[create disabled group owner mount_options type id],
                        /\A(nfs|smb|rsync|sshfs|bindfs|cifs)_|\Aautomount\z|\Amap_(uid|gid)\z/)
      f = { "host" => h, "guest" => g, "line" => loc[1] }
      f["id"] = want_str("#{setting} id", o["id"])
      f["type"] = want_str("#{setting} type", o["type"])
      f["create"] = o["create"] ? true : false
      f["disabled"] = o["disabled"] ? true : false
      f["owner"] = want_str("#{setting} owner", o["owner"])
      f["group"] = want_str("#{setting} group", o["group"])
      f["mount_options"] = want_strs("#{setting} mount_options", o["mount_options"])
      extra = {}
      o.each do |k, v|
        next if %w[create disabled group owner mount_options type id].include?(k)
        extra[k] = plain_value("#{setting} #{k}", v)
      end
      f["options"] = extra
      @scope.add(:folder, nil, f, loc)
      nil
    end

    # config.vm.provision "shell", inline: "..."   or
    # config.vm.provision "name", type: "shell" do |s| ... end
    def provision(first = nil, *args, &blk)
      loc = U.user_loc
      opts = args.last.is_a?(Hash) ? args.pop.dup : {}
      opts = opts.each_with_object({}) { |(k, v), h| h[k.to_s] = v }
      setting = "config.vm.provision"
      if first.nil? && !opts.key?("type")
        problem(setting, "needs a provisioner type, such as \"shell\"", loc)
        return nil
      end
      pos = first.nil? ? nil : U.str(first)
      type = opts.key?("type") ? U.str(opts.delete("type")) : nil
      name = opts.key?("name") ? U.str(opts.delete("name")) : nil
      typeless = false
      if type.nil?
        # The first argument is the type, unless it is the name of a provisioner
        # defined in an outer scope (an override); that is decided when merging.
        type = pos
        typeless = name.nil? && !PROVISIONER_TYPES.include?(pos.to_s)
        pos = nil
      end
      name ||= pos
      run = opts.key?("run") ? opts.delete("run") : nil
      before = opts.delete("before")
      after = opts.delete("after")
      preserve = opts.delete("preserve_order") ? true : false
      run = U.str(run)
      if run && !%w[once always never].include?(run)
        problem("#{setting} run", "run must be \"once\", \"always\" or \"never\", got #{run.inspect}", loc)
      end
      options = plain_value(setting, opts) || {}
      if blk
        pr = ProvisionerProxy.new(@scope, options)
        blk.call(pr)
        options = pr.options
      end
      @scope.add(:provision, nil,
                 { "type" => type, "name" => name, "first" => typeless ? type : nil, "run" => run, "before" => U.str(before),
                   "after" => U.str(after), "options" => options, "line" => loc[1],
                   "preserve" => preserve, "typeless" => typeless }, loc)
      nil
    end

    # config.vm.disk :disk, size: "40GB", primary: true
    def disk(kind = nil, opts = nil, *_rest)
      loc = U.user_loc
      opts ||= {}
      kind = kind.to_s
      setting = "config.vm.disk #{kind}"
      o = check_options(setting, opts, %w[size primary name file disk_ext])
      unless kind == "disk"
        problem(setting, "#{kind.empty? ? "this disk type" : kind} is not supported; only disks are", loc)
        return nil
      end
      unless o["primary"] == true
        problem(setting, "only the primary disk (primary: true) can be configured; additional disks " \
                "are not supported", loc)
        return nil
      end
      size = U.bytes(o["size"], 1)
      if size.nil? || size <= 0
        problem(setting, "primary disk needs a size such as \"40GB\"", loc)
        return nil
      end
      @scope.add(:set, "disk_gib", (size + 1024**3 - 1) / 1024**3, loc)
      nil
    end

    private

    def assign(key, v)
      loc = U.user_loc
      setting = "config.vm.#{key}"
      val =
        case key
        when "box", "hostname", "post_up_message", "box_checksum", "box_download_checksum"
          want_str(setting, v)
        when "box_checksum_type", "box_download_checksum_type"
          want_str(setting, v)
        when "box_url"
          want_strs(setting, v)
        when "box_version"
          list = want_strs(setting, v)
          list && list.join(", ")
        when "box_check_update"
          want_bool(setting, v)
        when "boot_timeout"
          want_int(setting, v)
        when "communicator"
          # Commands, files and terminals go through the agent whatever this says.
          s = want_str(setting, v)
          if s && !%w[ssh winrm].include?(s)
            problem(setting, "only \"ssh\" and \"winrm\" are accepted, got #{s.inspect}", loc)
          elsif s == "winrm"
            warning(setting, "\"winrm\" is accepted and not used: the machine's agent runs commands, transfers files and " \
                    "opens terminals, so WinRM is never started or contacted", loc)
          end
          s
        when "guest"
          s = want_str(setting, v)
          problem(setting, "only Linux and Windows guests are supported, got #{s.inspect}", loc) if s && !%w[linux windows].include?(s)
          s
        when "box_architecture"
          s = v.nil? ? nil : want_str(setting, v)
          unless s.nil? || %w[auto amd64 x86_64].include?(s)
            problem(setting, "only x86_64 (amd64) is supported, got #{s.inspect}", loc)
          end
          s
        else
          unknown(key)
          return
        end
      @values[key] = val
      name = { "box_download_checksum" => "box_checksum",
               "box_download_checksum_type" => "box_checksum_type" }[key] || key
      @scope.add(:set, "vm.#{name}", val, loc)
    end

    def unknown(key)
      key = key.chomp("=")
      setting = "config.vm.#{key}"
      if VM_UNSUPPORTED.include?(key)
        problem(setting, "is a Vagrant setting that wei doesn't support")
      else
        hint = U.suggest(key, VM_SUPPORTED + VM_UNSUPPORTED + VM_METHODS)
        problem(setting, "unknown setting#{hint ? " (did you mean config.vm.#{hint}?)" : ""}")
      end
    end
  end

  PROVISIONER_TYPES = %w[
    shell file ansible ansible_local puppet puppet_server chef_solo chef_zero chef_client
    chef_apply docker podman salt cfengine ansible_local container_runtime reload
  ].freeze

  # The object a provisioner block receives: records every attribute.
  class ProvisionerProxy
    attr_reader :options

    def initialize(scope, options)
      @scope = scope
      @options = options
    end

    def method_missing(name, *args, &blk)
      n = name.to_s
      return super if n.start_with?("to_")
      if n.end_with?("=") && !n.end_with?("==")
        @options[n.chomp("=")] = plain(args[0])
        args[0]
      elsif args.empty? && blk.nil?
        @options[n]
      else
        # A method call such as chef.add_recipe "x": the calls are kept, in order.
        list = (@options[n] ||= [])
        list = @options[n] = [list] unless list.is_a?(Array)
        list << (args.size == 1 ? plain(args[0]) : plain(args))
        nil
      end
    end

    def respond_to_missing?(*)
      false
    end

    private

    def plain(v)
      U.unrep.clear
      r = U.plain(v)
      U.unrep.uniq.each do |c|
        @scope.problem("config.vm.provision", "a #{c} can't be represented in the result and is dropped")
      end
      r
    end
  end

  # config.ssh
  class SSHProxy < Recorder
    def initialize(scope)
      super
      @values = {}
    end

    def method_missing(name, *args, &blk)
      n = name.to_s
      return super if implicit_conversion?(n)
      if n.end_with?("=") && !n.end_with?("==")
        assign(n.chomp("="), args[0])
        args[0]
      elsif args.empty? && blk.nil?
        @values[n]
      else
        unknown(n)
        nil
      end
    end

    private

    def assign(key, v)
      loc = U.user_loc
      setting = "config.ssh.#{key}"
      val =
        case key
        when "username", "shell" then want_str(setting, v)
        when "forward_agent", "forward_x11" then want_bool(setting, v)
        when "extra_args"
          if v.is_a?(String)
            require "shellwords"
            Shellwords.split(U.u8(v))
          else
            want_strs(setting, v)
          end
        else
          unknown(key)
          return
        end
      @values[key] = val
      @scope.add(:set, "ssh.#{key}", val, loc)
    end

    def unknown(key)
      key = key.chomp("=")
      setting = "config.ssh.#{key}"
      if SSH_UNSUPPORTED.include?(key)
        problem(setting, "is a Vagrant setting that wei doesn't support")
      else
        hint = U.suggest(key, SSH_SUPPORTED + SSH_UNSUPPORTED)
        problem(setting, "unknown setting#{hint ? " (did you mean config.ssh.#{hint}?)" : ""}")
      end
    end
  end

  # config.vagrant
  class VagrantProxy < Recorder
    def method_missing(name, *args, &blk)
      n = name.to_s
      return super if implicit_conversion?(n)
      if n.end_with?("=") && !n.end_with?("==")
        assign(n.chomp("="), args[0])
        args[0]
      elsif args.empty? && blk.nil?
        @values && @values[n]
      else
        unknown(n)
        nil
      end
    end

    private

    def assign(key, v)
      loc = U.user_loc
      setting = "config.vagrant.#{key}"
      (@values ||= {})[key] = v
      case key
      when "plugins"
        names =
          case v
          when Hash then v.keys.map { |k| U.u8(k.to_s) }
          when Array then v.map { |x| x.is_a?(Hash) ? x.keys.map { |k| U.u8(k.to_s) } : U.u8(x.to_s) }.flatten
          when nil then []
          else [U.u8(v.to_s)]
          end
        Loader.plugins.concat(names) unless @scope.quiet?
        warning(setting, "wei doesn't install Vagrant plugins; " \
                "#{names.join(", ")} will not be available", loc)
      when "host"
        warning(setting, "has no effect; wei doesn't use Vagrant's host detection", loc)
      when "sensitive"
        list = v.is_a?(Array) ? v : [v]
        list.compact.each { |x| Loader.sensitive << U.u8(x.to_s) } unless @scope.quiet?
      else
        unknown(key)
      end
    end

    def unknown(key)
      key = key.chomp("=")
      hint = U.suggest(key, %w[host plugins sensitive])
      problem("config.vagrant.#{key}", "unknown setting#{hint ? " (did you mean config.vagrant.#{hint}?)" : ""}")
    end
  end

  # config.winrm, config.winssh, config.nfs, config.push: documented, not supported.
  class UnsupportedProxy < Recorder
    def initialize(scope, name, why)
      super(scope)
      @name = name
      @why = why
    end

    def method_missing(name, *args, &blk)
      n = name.to_s
      return super if implicit_conversion?(n)
      problem("#{@name}.#{n.chomp("=")}", @why)
      nil
    end
  end

  # config.winrm and config.winssh: settings of a Windows guest's way in, which
  # an agent replaces. Accepted so that a Vagrantfile written for Windows loads;
  # each setting is said to have no effect, once.
  class AcceptedProxy < Recorder
    def initialize(scope, name, why)
      super(scope)
      @name = name
      @why = why
    end

    def method_missing(name, *args, &blk)
      n = name.to_s
      return super if implicit_conversion?(n)
      warning("#{@name}.#{n.chomp("=")}", "#{@why}; this setting has no effect")
      blk.call(self) if blk
      nil
    end
  end

  # config.tailnet and config.tailscale: a machine joins a tailnet only when a person says so (the CLI, the web UI or the API),
  # and an auth key is never kept in a Vagrantfile: it is a secret, and a Vagrantfile is a file that is shared and committed.
  class TailnetProxy < UnsupportedProxy
    KEY_NAMES = %w[auth_key authkey auth_key_file authkey_file key].freeze

    def method_missing(name, *args, &blk)
      n = name.to_s
      return super if implicit_conversion?(n)
      setting = n.chomp("=")
      if KEY_NAMES.include?(setting) || setting.include?("key")
        problem("#{@name}.#{setting}", "an auth key does not belong in a Vagrantfile (it is a secret, and the file is shared): " \
          "set it with `wei tailnet key set` (for one environment, add --env NAME) or in the web UI")
      else
        problem("#{@name}.#{setting}", "a Vagrantfile can't put a machine on a tailnet: a person does it with `wei tailnet enable`, in the web UI or through the API")
      end
      nil
    end
  end

  class PushProxy < UnsupportedProxy
    def define(name = nil, *_args, &_blk)
      problem("config.push.define #{name}", @why)
      nil
    end
  end

  # Settings of a plugin (config.hostmanager.enabled = true): accepted, ignored.
  class PluginProxy
    def initialize
      @v = {}
    end

    def method_missing(name, *args, &blk)
      n = name.to_s
      return super if n.start_with?("to_")
      if n.end_with?("=") && !n.end_with?("==")
        @v[n.chomp("=")] = args[0]
      elsif args.empty? && blk.nil?
        @v[n]
      else
        blk.call(self) if blk
        nil
      end
    end

    def respond_to_missing?(*)
      false
    end
  end

  # config.trigger
  class TriggerProxy < Recorder
    def before(*args, &blk)
      add("before", args, blk)
    end

    def after(*args, &blk)
      add("after", args, blk)
    end

    def instead_of(*_args, &_blk)
      problem("config.trigger.instead_of", "is not supported; use before or after")
      nil
    end

    def method_missing(name, *args, &blk)
      n = name.to_s
      return super if implicit_conversion?(n)
      problem("config.trigger.#{n}", "unknown trigger method (use before or after)")
      nil
    end

    private

    def add(when_, args, blk)
      loc = U.user_loc
      args = args.dup
      opts = args.last.is_a?(Hash) ? args.pop : {}
      actions = args.flatten.map { |a| U.u8(a.to_s) }
      if actions.empty?
        problem("config.trigger.#{when_}", "needs an action, such as :up", loc)
        return nil
      end
      t = { "when" => when_, "actions" => actions, "line" => loc[1] }
      attrs = TriggerAttrs.new(@scope, t, when_)
      opts.each { |k, v| attrs.assign(k.to_s, v, loc) }
      blk.call(attrs) if blk
      @scope.add(:trigger, nil, t, loc)
      nil
    end
  end

  # The object a trigger block receives.
  class TriggerAttrs < Recorder
    ATTRS = %w[name info warn on_error ignore only_on run run_remote exit_codes abort ruby type].freeze

    def initialize(scope, t, when_)
      super(scope)
      @t = t
      @when = when_
    end

    def ruby(*args, &blk)
      if blk || !args.empty?
        assign("ruby", blk || args[0], U.user_loc)
      end
      nil
    end

    def warn=(v)
      assign("warn", v, U.user_loc)
    end

    def warn(*args)
      if args.empty?
        @t["warn"]
      else
        assign("warn", args[0], U.user_loc)
      end
    end

    def method_missing(name, *args, &blk)
      n = name.to_s
      return super if implicit_conversion?(n)
      if n.end_with?("=") && !n.end_with?("==")
        assign(n.chomp("="), args[0], U.user_loc)
        args[0]
      elsif args.empty? && blk.nil?
        ATTRS.include?(n) ? @t[n] : (unknown(n); nil)
      else
        unknown(n)
        nil
      end
    end

    def assign(key, v, loc)
      setting = "config.trigger.#{@when} #{key}"
      case key
      when "name", "info", "warn"
        @t[key] = want_str(setting, v)
      when "on_error"
        s = want_str(setting, v)
        problem(setting, "must be :halt or :continue", loc) if s && !%w[halt continue].include?(s)
        @t[key] = s
      when "ignore"
        @t[key] = want_strs(setting, v)
      when "only_on"
        list = v.is_a?(Array) ? v.flatten : [v]
        @t["only_on_raw"] = list.map { |x| x.is_a?(Regexp) ? x : U.u8(x.to_s) }
      when "run", "run_remote"
        if v.is_a?(Hash)
          @t[key] = plain_value(setting, v)
        else
          problem(setting, "must be a hash such as {inline: \"...\"} or {path: \"...\"}", loc)
        end
      when "exit_codes"
        list = (v.is_a?(Array) ? v : [v]).map { |x| U.int(x) }
        if list.any?(&:nil?)
          problem(setting, "must be a number or a list of numbers", loc)
        else
          @t[key] = list
        end
      when "abort"
        if v == true
          @t[key] = 1
        elsif v == false || v.nil?
          @t[key] = nil
        elsif (i = U.int(v))
          @t[key] = i
        else
          problem(setting, "must be true or an exit code", loc)
        end
      when "ruby"
        problem("config.trigger.#{@when} ruby",
                "a Ruby block in a trigger can't run: the Ruby process has ended by then. " \
                "Use run (on the host) or run_remote (in the machine)", loc)
      when "type"
        s = want_str(setting, v)
        problem(setting, "must be :action, :command or :hook", loc) if s && !%w[action command hook].include?(s)
        @t[key] = s
      else
        unknown(key)
      end
      v
    end

    private

    def unknown(key)
      hint = U.suggest(key, ATTRS)
      problem("config.trigger.#{@when} #{key}", "unknown trigger setting#{hint ? " (did you mean #{hint}?)" : ""}")
    end
  end

  # ------------------------------------------------------------------ providers

  class IncusProvider < Recorder
    SETTINGS = %w[cpus memory type vm disk disk_size logs telemetry auto_sign_in agent_auto_update config incus_config].freeze
    attr_reader :values

    def initialize(scope)
      super
      @values = {}
      @config = {}
    end

    def config=(h)
      store_config(h)
    end
    alias incus_config= config=

    def method_missing(name, *args, &blk)
      n = name.to_s
      return super if implicit_conversion?(n)
      if n.end_with?("=") && !n.end_with?("==")
        assign(n.chomp("="), args[0])
        args[0]
      elsif args.empty? && blk.nil?
        n == "incus_config" ? @config : @values[n]
      else
        unknown(n)
        nil
      end
    end

    def config
      @config
    end
    alias incus_config config

    private

    def store_config(h)
      setting = "config.vm.provider incus config"
      unless h.is_a?(Hash)
        problem(setting, "expected a hash of Incus options")
        return
      end
      @config = {}
      h.each { |k, v| @config[U.u8(k.to_s)] = v }
    end

    def assign(key, v)
      setting = "config.vm.provider incus #{key}"
      case key
      when "cpus"
        i = want_int(setting, v)
        if i && i < 1
          problem(setting, "must be at least 1")
          i = nil
        end
        @values["cpus"] = i
      when "memory"
        b = v.nil? ? nil : U.bytes(v, 1024 * 1024)
        if !v.nil? && (b.nil? || b <= 0)
          problem(setting, "must be a number of MiB or a string such as \"2GB\", got #{v.inspect}")
        end
        @values["memory"] = b && (b + 1024**2 - 1) / 1024**2
      when "type"
        s = want_str(setting, v)
        if s && !%w[container vm].include?(s)
          problem(setting, "must be \"container\" or \"vm\", got #{s.inspect}")
          s = nil
        end
        @values["type"] = s
      when "vm"
        @values["type"] = want_bool(setting, v) ? "vm" : "container" unless v.nil?
      when "disk", "disk_size"
        b = v.nil? ? nil : U.bytes(v, 1024**3)
        if !v.nil? && (b.nil? || b <= 0)
          problem(setting, "must be a number of GiB or a string such as \"40GB\", got #{v.inspect}")
        end
        @values["disk"] = b && (b + 1024**3 - 1) / 1024**3
      when "logs"
        # Off unless a person or this says on: logs contain secrets. Unset says nothing.
        @values["logs"] = want_bool(setting, v) unless v.nil?
      when "telemetry"
        # Off unless a person or this says on: what applications send can hold secrets. Unset says nothing.
        @values["telemetry"] = want_bool(setting, v) unless v.nil?
      when "auto_sign_in"
        # A Windows machine's user is signed in on the console at boot (on unless this says no).
        @values["auto_sign_in"] = want_bool(setting, v) unless v.nil?
      when "agent_auto_update"
        # The daemon replaces an old guest agent by itself unless this says no for the machine.
        @values["agent_auto_update"] = want_bool(setting, v) unless v.nil?
      when "config", "incus_config"
        store_config(v)
      else
        unknown(key)
      end
    end

    def unknown(key)
      key = key.chomp("=")
      hint = U.suggest(key, SETTINGS)
      problem("config.vm.provider incus #{key}", "unknown setting#{hint ? " (did you mean #{hint}?)" : ""}; " \
              "Incus options go in config")
    end
  end

  # A provider block of another provider: everything is accepted; cpus and
  # memory are remembered.
  class OtherProvider
    attr_reader :cpus, :memory_mib

    def initialize
      @v = {}
      @vmx = {}
      @cpus = nil
      @memory_mib = nil
    end

    def vmx
      @vmx
    end

    def customize(*args, &_blk)
      a = args.flatten
      if a[0].to_s == "modifyvm"
        a.each_with_index do |x, i|
          note("cpus", a[i + 1]) if x.to_s == "--cpus"
          note("memory", a[i + 1]) if x.to_s == "--memory"
        end
      elsif a[0].to_s == "cgroup.memory.limit_in_bytes"
        b = U.bytes(a[1].to_s, 1)
        @memory_mib ||= b && (b + 1024**2 - 1) / 1024**2
      end
      nil
    end

    def result
      m = @memory_mib
      c = @cpus
      if @vmx["memsize"] && (x = U.int(@vmx["memsize"]))
        m ||= x
      end
      if @vmx["numvcpus"] && (x = U.int(@vmx["numvcpus"]))
        c ||= x
      end
      [c, m]
    end

    def method_missing(name, *args, &blk)
      n = name.to_s
      return super if n.start_with?("to_")
      if n.end_with?("=") && !n.end_with?("==")
        k = n.chomp("=")
        @v[k] = args[0]
        note(k, args[0])
        args[0]
      elsif args.empty? && blk.nil?
        @v[n]
      else
        nil
      end
    end

    def respond_to_missing?(*)
      false
    end

    private

    def note(k, v)
      case k
      when "cpus"
        i = U.int(v)
        @cpus = i if i && i > 0
      when "memory", "maxmemory"
        b = v.is_a?(Integer) || v.is_a?(String) ? U.bytes(v, 1024 * 1024) : nil
        @memory_mib = (b + 1024**2 - 1) / 1024**2 if b && b > 0 && (k == "memory" || @memory_mib.nil?)
      end
    end
  end

  # ---------------------------------------------------------------------- scope

  Op = Struct.new(:kind, :name, :value, :loc, :key)

  class MachineDef
    attr_accessor :name, :primary, :autostart, :loc, :scope, :blocks

    def initialize(name, loc, scope)
      @name = name
      @loc = loc
      @scope = scope
      @blocks = []
      @primary = false
      @autostart = true
    end
  end

  # One level of configuration: the outer one (:root), a machine's (:machine)
  # or the override of a provider block (:override). It records operations;
  # Builder replays them in order.
  class Scope
    attr_reader :ops, :providers, :kind, :machines, :vm, :ssh, :vagrant, :trigger, :root
    attr_accessor :prefix

    def initialize(kind, root = nil, quiet = false)
      @kind = kind
      @root = root || self
      @quiet = quiet
      @ops = []
      @providers = []
      @prefix = []
      @counter = 0
      @machines = {}
      @plugin_proxies = {}
      @vm = VMProxy.new(self)
      @ssh = SSHProxy.new(self)
      @vagrant = VagrantProxy.new(self)
      @trigger = TriggerProxy.new(self)
      @winrm = AcceptedProxy.new(self, "config.winrm", "WinRM is not used: the machine's agent runs commands, transfers files and opens terminals")
      @winssh = AcceptedProxy.new(self, "config.winssh", "SSH to a Windows machine is not used: the machine's agent runs commands, transfers files and opens terminals")
      @nfs = UnsupportedProxy.new(self, "config.nfs", "NFS is not supported")
      @push = PushProxy.new(self, "config.push", "Vagrant Push is not supported")
      @tailnet = TailnetProxy.new(self, "config.tailnet", "")
      @tailscale = TailnetProxy.new(self, "config.tailscale", "")
    end

    attr_reader :winrm, :winssh, :nfs, :push, :tailnet, :tailscale

    def quiet?
      @quiet
    end

    def problem(setting, msg, loc = nil)
      Diag.problem(setting, msg, loc) unless @quiet
    end

    def warning(setting, msg, loc = nil)
      Diag.warning(setting, msg, loc) unless @quiet
    end

    def next_key
      @prefix + [@counter += 1]
    end

    def add(kind, name, value, loc = nil)
      @ops << Op.new(kind, name, value, loc || U.user_loc, next_key)
    end

    def add_provider(name, blk)
      loc = U.user_loc
      if blk.nil?
        problem("config.vm.provider", "needs a block", loc)
        return nil
      end
      @providers << [U.u8(name.to_s), blk, next_key, loc]
      nil
    end

    def define_machine(name, args, blk)
      loc = U.user_loc
      opts = args.last.is_a?(Hash) ? args.last : {}
      if @kind != :root
        problem("config.vm.define", "can't be nested inside a machine or provider block", loc)
        return nil
      end
      n = U.str(name)
      if n.nil? || n.empty?
        problem("config.vm.define", "needs a machine name", loc)
        return nil
      end
      md = (@machines[n] ||= MachineDef.new(n, loc, Scope.new(:machine, self, false)))
      opts.each do |k, v|
        case k.to_s
        when "primary"
          md.primary = v ? true : false
        when "autostart"
          md.autostart = v ? true : false
        else
          hint = U.suggest(k.to_s, %w[primary autostart])
          problem("config.vm.define #{n} #{k}", "unknown option#{hint ? " (did you mean #{hint}?)" : ""}", loc)
        end
      end
      md.blocks << [blk, next_key] if blk
      nil
    end

    def method_missing(name, *args, &blk)
      n = name.to_s
      return super if n.start_with?("to_")
      key = n.chomp("=")
      @plugin_proxies[key] ||= begin
        if KNOWN_PLUGIN_TOP.include?(key)
          warning("config.#{key}", "is a setting of a Vagrant plugin; wei doesn't run plugins, so it is ignored")
        else
          hint = U.suggest(key, CORE_TOP, 1)
          if hint
            problem("config.#{key}", "unknown setting (did you mean config.#{hint}?)")
          else
            warning("config.#{key}", "unknown setting, taken as the setting of a Vagrant plugin; it is ignored")
          end
        end
        PluginProxy.new
      end
      if n.end_with?("=") && !n.end_with?("==")
        args[0]
      else
        @plugin_proxies[key]
      end
    end

    def respond_to_missing?(*)
      false
    end
  end

  # ------------------------------------------------------------------- merging

  # Replays the operations of the layers, outside in, into one machine.
  class Builder
    attr_reader :sets, :networks, :folders, :provisioners, :triggers

    def initialize
      @sets = {}
      @networks = []
      @folders = [{ "host" => ".", "guest" => "/vagrant", "id" => nil, "type" => nil, "create" => false,
                    "disabled" => false, "owner" => nil, "group" => nil, "mount_options" => nil,
                    "options" => {}, "line" => 0, "default" => true }]
      @provisioners = []
      @triggers = []
    end

    def layer(ops, root_layer)
      ops.each { |op| apply(op, root_layer) }
    end

    def apply(op, root_layer)
      v = op.value
      case op.kind
      when :set
        if v.nil?
          @sets.delete(op.name)
        else
          @sets[op.name] = v
        end
      when :network
        i = v["id"].to_s.empty? ? nil : @networks.index { |n| n["kind"] == v["kind"] && n["id"] == v["id"] }
        i ? @networks[i] = v : @networks << v
      when :folder
        i = @folders.index do |f|
          f["guest"] == v["guest"] || (!v["id"].to_s.empty? && f["id"] == v["id"]) ||
            (f["default"] && v["id"] == "vagrant-root")
        end
        i ? @folders[i] = v : @folders << v
      when :provision
        provision(op)
      when :trigger
        @triggers << v unless root_layer
      end
    end

    def provision(op)
      v = op.value.dup
      v["key"] = op.key
      by = v["typeless"] ? v["first"] : v["name"]
      i = by ? @provisioners.index { |p| p["name"] == by } : nil
      if i
        old = @provisioners[i]
        merged = old.dup
        merged["options"] = old["options"].merge(v["options"])
        merged["type"] = v["type"] if v["type"] && !v["typeless"]
        %w[run before after].each { |k| merged[k] = v[k] if v[k] }
        merged["line"] = v["line"]
        merged["preserve"] = old["preserve"] || v["preserve"]
        merged["typeless"] = false
        if merged["preserve"]
          @provisioners[i] = merged
        else
          @provisioners.delete_at(i)
          merged["key"] = v["key"]
          @provisioners << merged
        end
      else
        v["typeless"] = false
        @provisioners << v
      end
    end

    def ordered_provisioners
      list = @provisioners
      if list.any? { |p| p["preserve"] }
        list = list.each_with_index.sort_by { |p, idx| [p["key"], idx] }.map(&:first)
      end
      list
    end
  end

  # ----------------------------------------------------------------- the Loader

  module Loader
    @configure_blocks = []
    @plugins = []
    @sensitive = []
    @vagrantfile = ""

    class << self
      attr_reader :plugins, :sensitive, :configure_blocks
      attr_accessor :vagrantfile

      def configure(version, blk)
        loc = U.user_loc
        v = version.to_s
        if blk.nil?
          raise ArgumentError, "Vagrant.configure needs a block"
        end
        case v
        when "2"
          @configure_blocks << blk
        when "1"
          Diag.problem("Vagrant.configure(\"1\")",
                       "Vagrant configuration version 1 is not supported; write the Vagrantfile " \
                       "for version 2: Vagrant.configure(\"2\")", loc)
        else
          Diag.problem("Vagrant.configure(#{v.inspect})",
                       "unknown configuration version #{v.inspect}; use Vagrant.configure(\"2\")", loc)
        end
        nil
      end

      def requirement_met?(reqs)
        reqs = reqs.flatten.map { |r| r.to_s.split(",") }.flatten.map(&:strip).reject(&:empty?)
        require "rubygems"
        Gem::Requirement.new(*reqs).satisfied_by?(Gem::Version.new(COMPAT_VERSION))
      end

      # --- running

      def run(path, args)
        @vagrantfile = U.u8(path)
        ARGV.replace(args)
        $0 = "vagrant"
        root = Scope.new(:root)
        load(path)
        @configure_blocks.each { |b| b.call(root) }
        finish(root)
      end

      def run_provider_blocks(scope, root)
        scope.providers.map do |name, blk, key, loc|
          if name == "incus"
            p = IncusProvider.new(scope)
            ov = Scope.new(:override, root, scope.quiet?)
            ov.prefix = key
            blk.call(p, ov)
            [name, p, ov, loc]
          else
            p = OtherProvider.new
            ov = Scope.new(:override, root, true)
            Diag.warning("config.vm.provider #{name}",
                         "settings of provider #{name} are ignored" +
                         (CPU_MEM_PROVIDERS.include?(name) ? " (cpus and memory are used only when there is no incus block)" : ""),
                         loc) unless scope.quiet?
            begin
              blk.call(p, ov)
            rescue StandardError, NotImplementedError => e
              Diag.warning("config.vm.provider #{name}",
                           "the block could not be evaluated and is ignored: #{e.class}: #{U.u8(e.message)}", loc)
            end
            [name, p, ov, loc]
          end
        end
      end

      def finish(root)
        # Machine blocks.
        root.machines.each_value do |md|
          md.blocks.each do |blk, key|
            md.scope.prefix = key
            blk.call(md.scope)
          end
        end
        # Provider blocks: the outer ones once, each machine's own after them.
        root_prov = run_provider_blocks(root, root)
        machines = []
        if root.machines.empty?
          md = MachineDef.new("default", [@vagrantfile, 0], Scope.new(:machine, root, false))
          md.autostart = true
          root.machines["default"] = md
        end
        primaries = []
        root.machines.each_value do |md|
          prov = root_prov + run_provider_blocks(md.scope, root)
          machines << build_machine(root, md, prov)
          primaries << md if md.primary
        end
        if primaries.size > 1
          primaries[1..-1].each do |md|
            Diag.problem("config.vm.define #{md.name} primary", "only one machine can be primary " \
                         "(#{primaries[0].name} already is)", md.loc)
          end
        end
        all_names = root.machines.keys
        root_triggers = root.ops.select { |o| o.kind == :trigger }.map { |o| finish_trigger(o.value, all_names) }
        machines.each { |m| m["triggers"] = m["triggers"].map { |t| finish_trigger(t, all_names) } }
        {
          "machines" => machines,
          "triggers" => root_triggers,
          "plugins" => @plugins.uniq,
          "sensitive" => @sensitive.uniq,
          "warnings" => Diag.sorted(Diag.warnings),
          "problems" => Diag.sorted(Diag.problems),
        }
      end

      def finish_trigger(t, machine_names)
        t = t.dup
        t.delete("only_on_raw").tap do |raw|
          next unless raw
          t["only_on"] = raw.flat_map do |x|
            x.is_a?(Regexp) ? machine_names.select { |n| x =~ n } : [x]
          end
        end
        t
      end

      def build_machine(root, md, providers)
        b = Builder.new
        b.layer(root.ops, true)
        b.layer(md.scope.ops, false)
        incus = providers.select { |name, *_| name == "incus" }
        incus.each { |_, _, ov, _| b.layer(ov.ops, false) } # root's first, the machine's after
        s = b.sets

        inc = {}
        cfg = {}
        incus.each do |_, p, _, _|
          p.values.each { |k, v| v.nil? ? inc.delete(k) : inc[k] = v }
          p.config.each { |k, v| cfg[k] = config_value(k, v) }
        end
        cpus = inc["cpus"]
        mem = inc["memory"]
        if incus.empty?
          others = providers.reject { |name, *_| name == "incus" }
          ordered = CPU_MEM_PROVIDERS.flat_map { |n| others.select { |x| x[0] == n } } +
                    others.reject { |x| CPU_MEM_PROVIDERS.include?(x[0]) }
          merged = {}
          ordered.each do |name, p, _, _|
            c, m = p.result
            r = (merged[name] ||= [nil, nil])
            r[0] = c if c
            r[1] = m if m
          end
          merged.each_value do |c, m|
            cpus ||= c
            mem ||= m
          end
        end
        disk = inc["disk"] || s["disk_gib"]

        ssh = {
          "username" => s["ssh.username"], "forward_agent" => s["ssh.forward_agent"] ? true : false,
          "forward_x11" => s["ssh.forward_x11"] ? true : false, "shell" => s["ssh.shell"],
          "extra_args" => s["ssh.extra_args"],
        }
        {
          "name" => md.name,
          "primary" => md.primary,
          "autostart" => md.autostart,
          "box" => s["vm.box"].to_s,
          "box_url" => s["vm.box_url"],
          "box_version" => s["vm.box_version"],
          "box_checksum" => s["vm.box_checksum"],
          "box_checksum_type" => s["vm.box_checksum_type"],
          "box_check_update" => s["vm.box_check_update"],
          "hostname" => s["vm.hostname"],
          "boot_timeout" => s["vm.boot_timeout"],
          "guest" => s["vm.guest"],
          "communicator" => s["vm.communicator"],
          "post_up_message" => s["vm.post_up_message"],
          "cpus" => cpus,
          "memory_mib" => mem,
          "disk_gib" => disk,
          "vm" => inc["type"] ? inc["type"] == "vm" : nil,
          "logs" => inc["logs"],
          "telemetry" => inc["telemetry"],
          "auto_sign_in" => inc["auto_sign_in"],
          "agent_auto_update" => inc["agent_auto_update"],
          "incus_config" => cfg,
          "ssh" => ssh,
          "networks" => b.networks,
          "folders" => b.folders.map { |f| f.reject { |k, _| k == "default" } },
          "provisioners" => b.ordered_provisioners.map do |p|
            p.reject { |k, _| %w[key preserve typeless first].include?(k) }
          end,
          "triggers" => b.triggers,
          "line" => md.loc[1],
        }
      end

      def config_value(key, v)
        case v
        when String then U.u8(v)
        when Symbol, Integer, Float, true, false then U.u8(v.to_s)
        when nil then ""
        else
          Diag.problem("config.vm.provider incus config #{key}", "the value must be a string, number or boolean")
          ""
        end
      end

      # --- errors

      def lib_dirs
        @lib_dirs ||= begin
          c = RbConfig::CONFIG
          dirs = %w[rubylibdir rubyarchdir sitelibdir sitearchdir vendorlibdir vendorarchdir rubylibprefix].map { |k| c[k] }
          dirs += Gem.path if defined?(Gem) && Gem.respond_to?(:path)
          dirs << Gem.default_dir if defined?(Gem) && Gem.respond_to?(:default_dir)
          dirs.compact.reject(&:empty?).map { |d| File.join(d, "") }
        end
      end

      def user_frame?(path)
        return false if path.nil? || path == SELF || path == "-e" || path.start_with?("<internal:") || path.start_with?("(eval")
        return false if lib_dirs.any? { |d| path.start_with?(d) }
        true
      end

      def frames(e)
        (e.backtrace || []).map do |s|
          s = U.u8(s)
          m = s.match(/\A(.*?):(\d+)(?::in (.*))?\z/)
          m ? [m[1], m[2].to_i, s] : [nil, 0, s]
        end
      end

      def error_info(e)
        kind = "exception"
        file = @vagrantfile
        line = 0
        msg = U.u8(e.message)
        bt = frames(e).select { |p, _, _| user_frame?(p) }
        # Some Rubies show a call through a built-in method (require, load) as
        # an extra frame at the same place.
        bt = bt.each_with_index.reject { |(p, l, _), i| i > 0 && bt[i - 1][0] == p && bt[i - 1][1] == l }.map(&:first)
        if e.is_a?(SyntaxError)
          kind = "syntax"
          bt = []
          path = e.respond_to?(:path) ? e.path : nil
          m = nil
          [path, @vagrantfile].compact.each do |p|
            m ||= msg.match(/#{Regexp.escape(U.u8(p))}:(\d+)/)
            file = U.u8(p) if m && file == @vagrantfile
          end
          m ||= msg.match(/^(.+?):(\d+):/)
          if m
            line = m[m.size - 1].to_i
            file = U.u8(m[1]) if m.size > 2
            msg = msg.sub(/\A#{Regexp.escape(file)}:#{line}:\s*/, "").sub(/ \(SyntaxError\)/, "")
          end
          lines = msg.lines
          msg = lines.first(14).join + (lines.size > 14 ? "..." : "")
          msg = msg.rstrip
        elsif e.is_a?(SystemExit)
          kind = "exit"
          msg = "the Vagrantfile called exit (status #{e.status})"
        elsif e.is_a?(Vagrant::Errors::VagrantVersionError)
          kind = "require_version"
        end
        if kind != "syntax" && (f = bt.first)
          file = f[0]
          line = f[1]
        end
        {
          "kind" => kind, "class" => e.class.name.to_s, "file" => file, "line" => line, "message" => msg,
          "backtrace" => bt.first(8).map { |_, _, s| s },
        }
      end
    end
  end

  def self.main
    builtin = defined?(Host)
    unless builtin
      out = IO.for_fd(3, "w")
      out.binmode
      out.close_on_exec = true
      $stdout.sync = true
      $stderr.sync = true
    end
    path = ARGV.shift
    args = ARGV.dup
    result =
      begin
        { "ok" => true, "config" => Loader.run(path, args) }
      rescue Exception => e # rubocop:disable Lint/RescueException
        begin
          { "ok" => false, "error" => Loader.error_info(e) }
        rescue Exception => e2
          { "ok" => false, "error" => { "kind" => "loader", "class" => e2.class.name.to_s, "file" => path.to_s,
                                         "line" => 0, "message" => "internal error: #{U.u8(e2.message)}",
                                         "backtrace" => (e2.backtrace || []).first(8).map { |x| U.u8(x) } } }
        end
      end
    if builtin
      ::Host.call("result", U.json(result))
      __run_at_exit
    else
      out.write(U.json(result))
      out.flush
      out.close
    end
  end
end

# ------------------------------------------------------------------ Vagrant API

module Vagrant
  VERSION = WeiLoader::COMPAT_VERSION

  module Errors
    class VagrantError < StandardError; end
    class VagrantVersionError < VagrantError; end
  end

  module Util
    class Platform
      class << self
        def windows?
          false
        end

        def wsl?
          File.exist?("/proc/sys/fs/binfmt_misc/WSLInterop") || File.exist?("/run/WSL")
        end

        def darwin?
          RUBY_PLATFORM.include?("darwin")
        end

        def linux?
          RUBY_PLATFORM.include?("linux")
        end

        def bsd?
          RUBY_PLATFORM.include?("bsd")
        end

        def cygwin?
          false
        end

        def msys?
          false
        end

        def windows_hyperv_enabled?
          false
        end
      end
    end
  end

  # What Vagrant.plugin("2") gives to a Vagrantfile that looks at plugins:
  # no plugins are registered.
  class PluginManager
    def registered
      []
    end

    def commands
      {}
    end

    def config
      {}
    end

    def provisioners
      {}
    end

    def synced_folders
      {}
    end

    def hosts
      {}
    end

    def guests
      {}
    end

    def providers
      {}
    end

    def communicators
      {}
    end
  end

  class PluginVersion
    def manager
      PluginManager.new
    end
  end

  class << self
    def configure(version = nil, &blk)
      WeiLoader::Loader.configure(version, blk)
    end

    def require_version(*reqs)
      list = reqs.flatten.map { |r| r.to_s.split(",") }.flatten.map(&:strip).reject(&:empty?)
      return nil if WeiLoader::Loader.requirement_met?(list)
      raise Errors::VagrantVersionError,
            "This Vagrantfile requires Vagrant #{list.join(", ")}, but wei is compatible " \
            "with Vagrant #{WeiLoader::COMPAT_LEVEL} (it reports version #{VERSION})."
    end

    def version?(*reqs)
      WeiLoader::Loader.requirement_met?(reqs)
    end

    # No Vagrant plugin is available.
    def has_plugin?(_name = nil, _version = nil)
      false
    end

    def plugin(version = "2", component = nil)
      return PluginVersion.new if component.nil?
      Class.new
    end
  end
end

WeiLoader.main
