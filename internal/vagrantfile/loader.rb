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

  CORE_TOP = %w[vm ssh winrm winssh vagrant nfs trigger push tailnet tailscale volume wei].freeze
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

    # The gather settings of `gossip`: when, and what (trees by path, with the notes found by name, and notes sources of their own).
    def gather_request(setting, o, g)
      unless o["gather"].nil?
        w = want_str("#{setting} gather", o["gather"])
        if w == "provision"
          problem("#{setting} gather", "is \"provision\", which is not built yet: manual or interval")
        elsif !w.nil? && !%w[manual interval].include?(w)
          problem("#{setting} gather", "is #{w.inspect}: manual or interval")
        elsif !w.nil?
          g["gather"] = w
        end
      end
      unless o["interval"].nil?
        i = want_int("#{setting} interval", o["interval"])
        g["interval_seconds"] = i unless i.nil?
      end
      unless o["paths"].nil?
        list = o["paths"].is_a?(Array) ? o["paths"].flatten : [o["paths"]]
        paths = []
        list.each_with_index do |e, n|
          st = "#{setting} paths[#{n}]"
          if e.is_a?(Hash)
            h = check_options(st, e, %w[path name notes private])
            path = want_str("#{st} path", h["path"])
            problem("#{st} path", "is needed: the tree's folder in the machine") if h["path"].nil?
            next if path.nil?
            r = { "path" => path }
            nm = want_str("#{st} name", h["name"])
            r["name"] = nm unless nm.nil?
            ns = want_strs("#{st} notes", h["notes"])
            r["notes"] = ns unless ns.nil?
            pv = want_strs("#{st} private", h["private"])
            r["private"] = pv unless pv.nil?
            paths << r
          elsif (path = want_str(st, e))
            paths << { "path" => path }
          end
        end
        g["paths"] = paths unless paths.empty?
      end
      unless o["notes"].nil?
        list = o["notes"].is_a?(Array) ? o["notes"].flatten : [o["notes"]]
        notes = []
        list.each_with_index do |e, n|
          st = "#{setting} notes[#{n}]"
          unless e.is_a?(Hash)
            problem(st, "is a hash { path: \"/home/dev/notes\", name: \"notes\" }")
            next
          end
          h = check_options(st, e, %w[path name private])
          path = want_str("#{st} path", h["path"])
          name = want_str("#{st} name", h["name"])
          problem("#{st} path", "is needed: the folder or the file in the machine") if h["path"].nil?
          problem("#{st} name", "is needed: what the source is called in Gossip") if h["name"].nil?
          next if path.nil? || name.nil?
          r = { "path" => path, "name" => name }
          pv = want_bool("#{st} private", h["private"])
          r["private"] = true if pv == true
          notes << r
        end
        g["notes"] = notes unless notes.empty?
      end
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

  # config.wei.gossip: what a Vagrantfile proposes for the environment's Gossip. One setting, `remotes`: the repositories outside the environment that
  # Gossip fetches from, and the policy for what it may push (docs/gossip.md):
  #   config.wei.gossip.remotes = [{ name: "origin", url: "https://git.example.org/team/repo.git", fetch: { every: 3600 },
  #     push: [{ from: "*/wip/*", action: :deny }, { machine: "web", to: "wei/*", action: :allow, sign: :resign, where: { commits: 50, ff: true }, rate: 6 }] }]
  # A proposal: a person confirms it, and the daemon holds the credential (write-only), so a Vagrantfile carries none: a key that looks like one is
  # refused, naming it and never its value. The loader checks the shape (a known key, the type of its value); what an address, a name or a rule
  # may say is the API's to judge, and `wei` says it with the same words (api.EnvironmentGossipErrors).
  class WeiGossipProxy < Recorder
    MAX_REMOTES = 16
    REMOTE_KEYS = %w[name url fetch push].freeze
    FETCH_KEYS = %w[enabled every every_seconds].freeze
    PUSH_KEYS = %w[from machine label kind to where action protected sign key override rate].freeze
    WHERE_KEYS = %w[commits files bytes ff].freeze
    PUSH_TEXT = %w[from machine label kind to action protected sign key override].freeze
    CREDENTIAL_WORDS = %w[credential credentials token password passwd secret key auth authorization header headers userinfo apikey api_key username user].freeze

    def initialize(scope)
      super
      @remotes = []
    end

    def remotes
      @remotes
    end

    def remotes=(v)
      @remotes = v.nil? ? [] : (v.is_a?(Array) ? v : [v])
      nil
    end

    # The remotes proposed, as hashes with the API's field names and string keys, in the order given. Nothing here echoes a value.
    def list
      flat = @remotes.flatten
      if flat.size > MAX_REMOTES
        problem("config.wei.gossip.remotes", "lists #{flat.size} remotes: at most #{MAX_REMOTES}")
        return []
      end
      out = []
      flat.each_with_index do |x, i|
        r = remote("config.wei.gossip.remotes[#{i}]", x)
        out << r unless r.nil?
      end
      out
    end

    def method_missing(name, *args, &blk)
      n = name.to_s
      return super if implicit_conversion?(n)
      setting = n.chomp("=")
      hint = U.suggest(setting, %w[remotes])
      problem("config.wei.gossip.#{setting}", "unknown setting#{hint ? " (did you mean config.wei.gossip.#{hint}?)" : " (config.wei.gossip has remotes)"}")
      nil
    end

    private

    # true when the key is one of the allowed; otherwise a Problem (a credential's, or an unknown key's) and false.
    def key_ok?(at, key, allowed)
      return true if allowed.include?(key)
      low = key.downcase
      if CREDENTIAL_WORDS.include?(low) || low.include?("token") || low.include?("secret") || low.include?("password")
        problem("#{at}.#{key}", "is a credential, which a Vagrantfile never carries: the daemon keeps a remote's credential (write-only) and a person gives it there")
      else
        hint = U.suggest(key, allowed)
        problem("#{at}.#{key}", "is not a field here (#{allowed.join(', ')})#{hint ? "; did you mean #{hint}?" : ""}")
      end
      false
    end

    def text(at, v)
      s = U.str(v)
      problem(at, "is text, not a #{v.class}") if s.nil? || s.empty?
      s.nil? || s.empty? ? nil : s
    end

    def whole(at, v)
      return v if v.is_a?(Integer)
      problem(at, "is a whole number, not a #{v.class}")
      nil
    end

    def flag(at, v)
      return v if v == true || v == false
      problem(at, "is true or false, not a #{v.class}")
      nil
    end

    def remote(at, x)
      unless x.is_a?(Hash)
        problem(at, "is a hash: {name: \"origin\", url: \"https://host/team/repo.git\"}, not a #{x.class}")
        return nil
      end
      r = {}
      good = true
      x.each do |k, v|
        key = k.to_s
        unless key_ok?(at, key, REMOTE_KEYS)
          good = false
          next
        end
        next if key == "fetch" && (v.nil? || v == false)
        w = if key == "fetch"
              fetch("#{at}.fetch", v)
            elsif key == "push"
              push("#{at}.push", v)
            else
              text("#{at}.#{key}", v)
            end
        w.nil? ? good = false : r[key] = w
      end
      if good
        problem("#{at}.name", "is needed") if r["name"].nil?
        problem("#{at}.url", "is needed") if r["url"].nil?
      end
      good && !r["name"].nil? && !r["url"].nil? ? r : nil
    end

    # fetch: true, { every: 3600 } or { enabled: true, every_seconds: 3600 }; giving it enables fetching unless it says enabled: false.
    def fetch(at, v)
      return { "enabled" => true } if v == true
      return nil if v.nil? || v == false
      unless v.is_a?(Hash)
        problem(at, "is true or { every: 3600 }, not a #{v.class}")
        return nil
      end
      f = {}
      ok = true
      enabled = true
      every = nil
      v.each do |k, w|
        key = k.to_s
        unless key_ok?(at, key, FETCH_KEYS)
          ok = false
          next
        end
        if key == "enabled"
          b = flag("#{at}.enabled", w)
          b.nil? ? ok = false : enabled = b
        else
          n = whole("#{at}.#{key}", w)
          if n.nil?
            ok = false
          elsif !every.nil?
            problem("#{at}.#{key}", "says what every does: give the time between fetches once")
            ok = false
          else
            every = n
          end
        end
      end
      return nil unless ok
      f["enabled"] = enabled
      f["every_seconds"] = every unless every.nil?
      f
    end

    def push(at, v)
      list = v.is_a?(Array) ? v.flatten : [v]
      out = []
      ok = true
      list.each_with_index do |e, i|
        w = rule("#{at}[#{i}]", e)
        w.nil? ? ok = false : out << w
      end
      ok ? out : nil
    end

    def rule(at, e)
      unless e.is_a?(Hash)
        problem(at, "is a hash: {from: \"*/wip/*\", action: :deny}, not a #{e.class}")
        return nil
      end
      r = {}
      ok = true
      e.each do |k, v|
        key = k.to_s
        unless key_ok?(at, key, PUSH_KEYS)
          ok = false
          next
        end
        w = nil
        if PUSH_TEXT.include?(key)
          w = text("#{at}.#{key}", v)
        elsif key == "rate"
          w = whole("#{at}.rate", v)
        else
          w = where("#{at}.where", v)
        end
        w.nil? ? ok = false : r[key] = w
      end
      ok ? r : nil
    end

    def where(at, v)
      unless v.is_a?(Hash)
        problem(at, "is a hash: {commits: 50, ff: true}, not a #{v.class}")
        return nil
      end
      w = {}
      ok = true
      v.each do |k, x|
        key = k.to_s
        unless key_ok?(at, key, WHERE_KEYS)
          ok = false
          next
        end
        n = key == "ff" ? flag("#{at}.ff", x) : whole("#{at}.#{key}", x)
        n.nil? ? ok = false : w[key] = n
      end
      ok ? w : nil
    end
  end

  # config.wei: what a Vagrantfile says about wei itself, for the whole Vagrantfile. One setting, `plugins`: the daemon's plugins that the project
  # depends on (config.wei.plugins = ["certs"]), and third-party packages it means, by the digest of the file ({name: "pg-backup", sha256: "..."}).
  # It is a proposal: a person reads what each plugin requires and turns it on (`wei plugin enable`, or the web UI), and a Vagrantfile never turns
  # one on, installs one, or fetches one. A plugin's settings, and anything a plugin keeps, do not belong in a file that is shared and committed.
  class WeiProxy < Recorder
    SETTINGS = %w[plugins gossip].freeze

    def initialize(scope)
      super
      @plugins = []
      @gossip = WeiGossipProxy.new(scope)
    end

    # config.wei.gossip.remotes: the remotes of the environment's Gossip, proposed.
    def gossip
      @gossip
    end

    def gossip_remotes
      @gossip.list
    end

    def plugins
      @plugins
    end

    def plugins=(v)
      @plugins = v.nil? ? [] : (v.is_a?(Array) ? v : [v])
      nil
    end

    FIELDS = %w[name sha256 url].freeze

    # The plugins listed, each a name (a plugin the daemon ships) or a hash {name:, sha256:, url:} (a third-party package, by the digest of its file):
    # as hashes with string keys, in the order given and each name once. A value that is neither, or a field that is not one of the three, is a
    # Problem that names it: nothing is guessed. Whether a name or a digest is right is for the daemon to say; and the daemon never fetches the url.
    def names
      out = []
      seen = {}
      @plugins.flatten.each_with_index do |x, i|
        at = "config.wei.plugins[#{i}]"
        if x.is_a?(Hash)
          h = {}
          bad = false
          x.each do |k, v|
            key = k.to_s
            if !FIELDS.include?(key)
              problem("#{at}.#{key}", "is not a field of a plugin (name, sha256 and url are)")
              bad = true
            elsif (sv = U.str(v)).nil? || sv.empty?
              problem("#{at}.#{key}", "is text (config.wei.plugins = [{name: \"pg-backup\", sha256: \"...\"}])")
              bad = true
            else
              h[key] = sv
            end
          end
          next if bad
          if h["name"].nil?
            problem(at, "has no name")
            next
          end
          n = h["name"]
        else
          n = U.str(x)
          if n.nil? || n.empty?
            problem("config.wei.plugins", "lists the names of the daemon's plugins, or {name:, sha256:} for a third-party package (config.wei.plugins = [\"certs\"]); " \
                                           "a plugin's settings are not in a Vagrantfile: a person chooses them when the plugin is turned on")
            next
          end
          h = { "name" => n }
        end
        if seen[n]
          problem(at, "lists #{n} twice") unless seen[n] == h
          next
        end
        seen[n] = h
        out << h
      end
      out
    end

    def method_missing(name, *args, &blk)
      n = name.to_s
      return super if implicit_conversion?(n)
      setting = n.chomp("=")
      hint = U.suggest(setting, SETTINGS)
      problem("config.wei.#{setting}", "unknown setting#{hint ? " (did you mean config.wei.#{hint}?)" : " (config.wei has plugins and gossip)"}")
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
    SETTINGS = %w[cpus memory type vm disk disk_size logs telemetry telemetry_ebpf auto_sign_in agent_auto_update isolation peer_network peer_default peer_rules egress egress_proxy_port egress_bytes_per_second egress_ask egress_allow ssh_agent mcp introspection certificates gossip tailnet_funnel volume parameter usb config incus_config].freeze
    EGRESS_RULE_KEYS = %w[ports port proto protocol ech methods method path_prefixes paths inspect client_cert during for expires_in until_stop].freeze
    # A Vagrantfile is kept in version control and read by everyone who can see the project: it never carries a secret, so the
    # headers that the host adds to the requests of a rule are not set here (wei egress allow ... --header-from-file).
    VOLUME_KEYS = %w[kind size path access mount files owner mode].freeze
    # config.volume (of the whole Vagrantfile) adds `members`: the machines it is for, by name or pattern.
    ENV_VOLUME_KEYS = (VOLUME_KEYS + %w[members]).freeze
    # A Vagrantfile is kept in version control and read by everyone who sees the project: it never carries the contents of a volume.
    # A config volume names files of the project (files: { "app.yml" => "config/app.yml" }); the contents of a secret volume are filled
    # by a person (wei volume file set).
    VOLUME_SECRET_KEYS = %w[value values data content contents secret secrets password passwords token tokens credentials credential api_key apikey bearer].freeze
    EGRESS_SECRET_KEYS = %w[credentials credential header headers token secret password authorization auth api_key apikey bearer].freeze
    # A rule may name the client certificate that the host presents upstream (client_cert: "name"), and never carries one: a certificate's key is a
    # credential, imported by a person (wei certs client import) and held by the daemon.
    EGRESS_KEY_MATERIAL_KEYS = %w[key keys pem pkcs12 p12 pfx private_key privatekey client_key key_file keyfile key_pem cert certs certificate certificates cert_pem
                                  certificate_pem client_certificate client_cert_pem client_cert_file client_cert_key passphrase].freeze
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

    # i.egress_allow "pypi.org", ports: [443]  /  i.egress_deny "ads.example.com"
    # What the project says an isolated machine may reach through its proxy (docs/egress.md). The daemon decides what it honours.
    def egress_allow(host = nil, opts = nil, *_rest)
      add_egress_rule("egress_allow", "allow", host, opts)
    end

    def egress_deny(host = nil, opts = nil, *_rest)
      add_egress_rule("egress_deny", "deny", host, opts)
    end

    # i.volume "data", size: "2GiB", path: "/srv/data", access: :ro, mount: :on_demand
    # This machine is a member of the environment's volume of that name (docs/volumes.md); the machines that name it make one volume.
    def volume(name = nil, opts = nil, *_rest)
      volume_record("config.vm.provider incus volume", name, opts, U.user_loc, false)
    end

    # What `volume` and the outer config.volume have in common: the options of a volume, checked. The outer one is for the
    # environment (members: by name or pattern); this daemon is the one that decides what a pattern reaches.
    def volume_record(setting, name, opts, loc, env_level)
      if name.is_a?(Hash) && opts.nil?
        opts = name
        name = opts["name"] || opts[:name]
      end
      n = U.str(name)
      if n.nil? || n.empty?
        problem(setting, "needs the volume's name: i.volume \"data\", size: \"2GiB\"", loc)
        return nil
      end
      (opts || {}).each_key do |k|
        next unless VOLUME_SECRET_KEYS.include?(k.to_s.downcase)
        problem("#{setting} #{n} #{k}", "a Vagrantfile does not carry what is in a volume: it is kept in version control and read by everyone who sees the project. " \
                                        "Fill a secret volume with `wei volume` instead (docs/volumes.md)", loc)
      end
      opts = (opts || {}).reject { |k, _| VOLUME_SECRET_KEYS.include?(k.to_s.downcase) }
      o = check_options("#{setting} #{n}", opts, (env_level ? ENV_VOLUME_KEYS : VOLUME_KEYS) + %w[name])
      r = { "name" => n }
      if env_level
        members = want_strs("#{setting} #{n} members", o["members"])
        if members
          members = members.map(&:strip)
          if members.empty? || members.any?(&:empty?)
            problem("#{setting} #{n} members", "takes machine names or patterns (* and ? only): members: [\"web\", \"worker-*\"]", loc)
          else
            r["members"] = members.uniq
          end
        end
      end
      %w[kind path access mount].each do |k|
        v = want_str("#{setting} #{n} #{k}", o[k])
        r[k] = v unless v.nil?
      end
      %w[owner mode].each do |k|
        next if o[k].nil?
        v = o[k].is_a?(Integer) && k == "mode" ? format("0%o", o[k]) : want_str("#{setting} #{n} #{k}", o[k])
        r[k] = v unless v.nil?
      end
      unless o["files"].nil?
        if o["files"].is_a?(Hash)
          files = {}
          o["files"].each do |key, path|
            ks = U.str(key)
            ps = U.str(path)
            if ks.nil? || ps.nil? || ks.empty? || ps.empty?
              problem("#{setting} #{n} files", "takes file names in the volume and the project files they come from: files: { \"app.yml\" => \"config/app.yml\" }", loc)
            else
              files[ks] = ps
            end
          end
          r["files"] = files
        else
          problem("#{setting} #{n} files", "takes file names in the volume and the project files they come from: files: { \"app.yml\" => \"config/app.yml\" }", loc)
        end
      end
      unless o["size"].nil?
        b = U.bytes(o["size"], 1024**3)
        if b.nil? || b < 1024**2 || b > 1024**4
          problem("#{setting} #{n} size", "must be a size from 1MiB to 1TiB, such as \"512MiB\" or \"2GiB\", got #{o["size"].inspect}", loc)
        else
          r["size"] = b
        end
      end
      (@values["volumes"] ||= []) << r.merge("line" => loc[1])
      nil
    end

    # i.parameter "database", "shop"
    # i.parameter "license", from_env: "SHOP_LICENSE"
    # i.parameter "keystore", from_file: "secrets/store.p12", encoding: "base64"
    # An answer for a parameter that the machine's box declares (wei/postgres, ...; docs/catalog.md). The daemon checks the name and the
    # value against the box's entry; the CLI reads an environment variable or a file when it maps the Vagrantfile (this loader only
    # records where the value comes from). `ENV["NAME"]` as the value is `from_env: "NAME"`. `password` is a fixed password for development:
    # it goes into the machine's credentials volume.
    def parameter(key = nil, value = nil, *_rest)
      setting = "config.vm.provider incus parameter"
      loc = U.user_loc
      k = U.str(key)
      if k.nil? || k.empty?
        problem(setting, "needs the parameter's name and its value: i.parameter \"database\", \"shop\"", loc)
        return nil
      end
      list = (@values["parameters"] ||= [])
      if list.any? { |p| p["name"] == k }
        problem("#{setting} #{k}", "the parameter is set twice", loc)
        return nil
      end
      rec = { "name" => k, "line" => loc[1] }
      if value.nil?
        problem("#{setting} #{k}", "needs a value: a string, a number, true or false, or from_env: or from_file:", loc)
        return nil
      elsif value.is_a?(Hash)
        o = check_options("#{setting} #{k}", value, %w[from_env from_file encoding])
        if o.key?("from_env") == o.key?("from_file")
          problem("#{setting} #{k}", "needs exactly one of from_env: \"NAME\" and from_file: \"path\"", loc)
          return nil
        end
        if o.key?("from_env")
          n = U.str(o["from_env"])
          if n.nil? || n !~ /\A[A-Za-z_][A-Za-z0-9_]{0,255}\z/
            problem("#{setting} #{k} from_env", "must be the name of an environment variable", loc)
            return nil
          end
          if o.key?("encoding")
            problem("#{setting} #{k} encoding", "applies to from_file: only", loc)
            return nil
          end
          rec["from_env"] = n
        else
          f = U.str(o["from_file"])
          if f.nil? || f.empty? || f.include?("\0")
            problem("#{setting} #{k} from_file", "must be the path of a file (relative to the Vagrantfile's folder)", loc)
            return nil
          end
          rec["from_file"] = f
          if o.key?("encoding")
            e = U.str(o["encoding"])
            unless e == "base64"
              problem("#{setting} #{k} encoding", "must be \"base64\" (the file's content is given as base64 text) or left out (the file is UTF-8 text)", loc)
              return nil
            end
            rec["encoding"] = e
          end
        end
      elsif (env = Host.env_name_of(value))
        rec["from_env"] = env
      else
        v = value.is_a?(String) ? value : (value.is_a?(Symbol) || value.is_a?(Integer) || value == true || value == false ? value.to_s : nil)
        if v.nil?
          problem("#{setting} #{k}", "expected a string, a number or true or false, or from_env: or from_file:", loc)
          return nil
        end
        rec["value"] = v
      end
      list << rec
      nil
    end

    # i.usb vendor: "0557", product: "2221", serial: "A1B2"
    # A USB device of the host that the machine is to have (docs/usb.md). It is a wish: the daemon takes it only when its usb.spec is
    # honor, and refuses the Vagrantfile otherwise. The ids are as `lsusb` shows them (four hexadecimal digits; a number such as 0x0557 is
    # taken too). Without a serial, it names every device of those ids, which the daemon will not attach when the host has two.
    def usb(opts = nil, *_rest)
      setting = "config.vm.provider incus usb"
      loc = U.user_loc
      unless opts.is_a?(Hash)
        problem(setting, "needs the device's ids: i.usb vendor: \"0557\", product: \"2221\"", loc)
        return nil
      end
      o = check_options(setting, opts, %w[vendor product serial])
      r = {}
      %w[vendor product].each do |k|
        v = o[k]
        v = format("%04x", v) if v.is_a?(Integer)
        v = want_str("#{setting} #{k}", v)
        if v.nil?
          problem("#{setting} #{k}", "is needed: four hexadecimal digits as `lsusb` shows them", loc) if o[k].nil?
          next
        end
        r["#{k}_id"] = v.downcase
      end
      sv = want_str("#{setting} serial", o["serial"])
      r["serial"] = sv unless sv.nil?
      return nil unless r["vendor_id"] && r["product_id"]
      (@values["usb"] ||= []) << r.merge("line" => loc[1])
      nil
    end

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

    def add_egress_rule(name, action, host, opts)
      setting = "config.vm.provider incus #{name}"
      loc = U.user_loc
      if host.is_a?(Hash) && opts.nil?
        opts = host
        host = nil
      end
      host = opts["host"] || opts[:host] if host.nil? && opts.is_a?(Hash)
      h = U.str(host)
      if h.nil? || h.empty?
        problem(setting, "needs a destination: a name, \"*.name\", \"**.name\", an address or a CIDR", loc)
        return nil
      end
      (opts || {}).each_key do |k|
        next unless EGRESS_SECRET_KEYS.include?(k.to_s.downcase)
        problem("#{setting} #{h} #{k}", "a Vagrantfile does not carry credentials: it is kept in version control and read by everyone who sees the project. " \
                                         "Add the header with `egress allow #{h} --inspect --header-from-file NAME=PATH` instead (docs/egress.md)", loc)
      end
      (opts || {}).each_key do |k|
        next unless EGRESS_KEY_MATERIAL_KEYS.include?(k.to_s.downcase)
        problem("#{setting} #{h} #{k}", "a Vagrantfile does not carry a certificate or a key: it is kept in version control and read by everyone who sees the project. " \
                                         "Name the client certificate with client_cert: \"NAME\" and import it with `wei certs client import NAME --cert FILE --key FILE` (docs/egress.md)", loc)
      end
      opts = (opts || {}).reject { |k, _| EGRESS_SECRET_KEYS.include?(k.to_s.downcase) || EGRESS_KEY_MATERIAL_KEYS.include?(k.to_s.downcase) }
      o = check_options("#{setting} #{h}", opts, EGRESS_RULE_KEYS + %w[host action])
      r = { "action" => action, "host" => h }
      ports = o["ports"] || o["port"]
      unless ports.nil?
        list = (ports.is_a?(Array) ? ports.flatten : [ports]).map { |x| U.int(x) }
        if list.any?(&:nil?)
          problem("#{setting} #{h} ports", "expected a port or a list of ports", loc)
        else
          r["ports"] = list
        end
      end
      %w[proto protocol ech during].each do |k|
        v = want_str("#{setting} #{h} #{k}", o[k])
        r[k] = v unless v.nil?
      end
      meth = want_strs("#{setting} #{h} methods", o["methods"] || o["method"])
      r["methods"] = meth.map { |x| x.upcase } unless meth.nil?
      pp = want_strs("#{setting} #{h} path_prefixes", o["path_prefixes"] || o["paths"])
      r["path_prefixes"] = pp unless pp.nil?
      secs = o["expires_in"] || o["for"]
      unless secs.nil?
        n = U.int(secs)
        if n.nil? || n < 1
          problem("#{setting} #{h} expires_in", "must be a number of seconds", loc)
        else
          r["expires_in"] = n
        end
      end
      r["until_stop"] = want_bool("#{setting} #{h} until_stop", o["until_stop"]) if o["until_stop"] == true
      r["inspect"] = true if want_bool("#{setting} #{h} inspect", o["inspect"]) == true
      cc = want_str("#{setting} #{h} client_cert", o["client_cert"])
      unless cc.nil?
        if cc =~ /\A[A-Za-z0-9][A-Za-z0-9_.-]{0,62}\z/
          r["client_cert"] = cc
        else
          problem("#{setting} #{h} client_cert", "must be the name of a client certificate (letters, digits, _ . -, up to 63 characters), imported with `wei certs client import`; a Vagrantfile never carries the certificate or its key", loc)
        end
      end
      (@values["egress_rules"] ||= []) << r.merge("line" => loc[1])
      nil
    end

    PEER_RULE_KEYS = %w[from to proto protocol ports port action].freeze

    def store_peer_rules(setting, v)
      return if v.nil?
      loc = U.user_loc
      list = v.is_a?(Array) ? v.flatten : [v]
      out = []
      list.each_with_index do |e, i|
        at = "#{setting}[#{i}]"
        if e.is_a?(Hash)
          o = check_options(at, e, PEER_RULE_KEYS)
          r = { "action" => "allow" }
          a = want_str("#{at} action", o["action"])
          unless a.nil?
            if %w[allow deny].include?(a)
              r["action"] = a
            else
              problem("#{at} action", "must be :allow or :deny, got #{a.inspect}", loc)
            end
          end
          %w[from to].each do |k|
            x = want_str("#{at} #{k}", o[k])
            if x.nil? || x.empty?
              problem("#{at} #{k}", "a rule needs a machine name (or \"*\") for #{k}", loc)
            else
              r[k] = x
            end
          end
          pr = want_str("#{at} proto", o["proto"] || o["protocol"])
          r["proto"] = pr unless pr.nil?
          ports = o["ports"].nil? ? o["port"] : o["ports"]
          unless ports.nil?
            l = (ports.is_a?(Array) ? ports.flatten : [ports]).map { |x| x.is_a?(Integer) ? x.to_s : U.str(x) }
            if l.any?(&:nil?)
              problem("#{at} ports", "expected a port, a range (\"6000-6010\") or a list of them", loc)
            else
              r["ports"] = l
            end
          end
          r["line"] = loc[1]
          out << r
        else
          x = U.str(e)
          if x.nil? || x.empty?
            problem(at, "expected a rule: a string like \"web -> db:5432\", or a hash with from, to, ports, proto and action", loc)
          else
            out << { "action" => "allow", "rule" => x, "line" => loc[1] }
          end
        end
      end
      @values["peer_rules"] = (@values["peer_rules"] || []) + out
    end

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
      when "telemetry_ebpf"
        # Trace the machine's HTTP and gRPC services with OpenTelemetry eBPF Instrumentation; it needs telemetry. Unset says nothing.
        @values["telemetry_ebpf"] = want_bool(setting, v) unless v.nil?
      when "auto_sign_in"
        # A Windows machine's user is signed in on the console at boot (on unless this says no).
        @values["auto_sign_in"] = want_bool(setting, v) unless v.nil?
      when "agent_auto_update"
        # The daemon replaces an old guest agent by itself unless this says no for the machine.
        @values["agent_auto_update"] = want_bool(setting, v) unless v.nil?
      when "isolation"
        # What the machine can reach (docs/egress.md): none (the default), peers (the machines of the environment only) or alone.
        s = want_str(setting, v)
        if s && !%w[none peers alone].include?(s)
          problem(setting, "must be :none, :peers or :alone, got #{s.inspect}")
          s = nil
        end
        @values["isolation"] = s
      when "peer_network"
        # How the machines of an environment stand toward each other, for isolation :peers (docs/egress.md): :filtered (the default),
        # :routed (filtered, and the machines reach each other only through the host's firewall; opt-in) or :open (no filter: a machine can spoof its peers).
        s = want_str(setting, v)
        if s.nil? || %w[filtered routed open].include?(s)
          @values["peer_network"] = s
        else
          problem(setting, "must be :filtered, :open or :routed, got #{s.inspect}")
        end
      when "peer_default"
        # What the machines of a routed environment may do toward each other when no rule says (docs/egress.md, "Between machines"): :allow (the default)
        # or :deny, which makes the environment restricted; the daemon holds it always, whatever egress.spec_rules says. The same in every machine.
        s = want_str(setting, v)
        if s.nil? || %w[allow deny].include?(s)
          @values["peer_default"] = s
        else
          problem(setting, "must be :allow or :deny, got #{s.inspect}")
        end
      when "peer_rules"
        # The rules between the machines: strings ("web -> db:5432", "api -> udp://db:5433", "* -> icmp://*") or hashes (from:, to:, ports:, proto:,
        # action:). The words of a string are read where the spec is made, with the same reading as `wei peers allow`.
        store_peer_rules(setting, v)
      when "egress"
        # How an isolated machine may reach beyond its peers: :transparent (the default of :peers), :proxy (the default of :alone)
        # or :none. The daemon refuses :transparent for :alone, naming the field.
        s = want_str(setting, v)
        if s.nil? || %w[none proxy transparent].include?(s)
          @values["egress"] = s
        else
          problem(setting, "must be :transparent, :proxy or :none, got #{s.inspect}")
        end
      when "egress_proxy_port"
        i = want_int(setting, v)
        if i && (i < 1024 || i > 65535)
          problem(setting, "must be a port from 1024 to 65535")
          i = nil
        end
        @values["egress_proxy_port"] = i
      when "egress_bytes_per_second"
        # The most the machine may carry through the host, in each direction (the daemon's own limit applies too, the lower holds).
        i = want_int(setting, v)
        if i && (i < 1024 || i > 1099511627776)
          problem(setting, "must be from 1024 (bytes a second) to 1099511627776")
          i = nil
        end
        @values["egress_bytes_per_second"] = i
      when "egress_ask"
        # false: nobody is asked about a destination that no rule covers (a CI run): it is refused.
        @values["egress_ask"] = want_bool(setting, v) unless v.nil?
      when "egress_allow"
        # A list of destinations: strings, or hashes with the options of egress_allow.
        unless v.nil?
          (v.is_a?(Array) ? v.flatten : [v]).each do |e|
            e.is_a?(Hash) ? egress_allow(nil, e) : egress_allow(e)
          end
        end
      when "ssh_agent"
        # What the machine's forwarded SSH agent may do (docs/ssh-agent.md); it applies with config.ssh.forward_agent = true. Unset says
        # nothing: the person confirms each signature and every key is listed.
        unless v.nil?
          if !v.is_a?(Hash)
            problem(setting, "expected a hash with keys, hosts, confirm and source")
          else
            o = check_options(setting, v, %w[keys hosts confirm source])
            r = {}
            %w[keys hosts].each do |k|
              l = want_strs("#{setting} #{k}", o[k])
              r[k] = l unless l.nil?
            end
            { "confirm" => %w[each never], "source" => %w[any cli daemon] }.each do |k, ok|
              x = want_str("#{setting} #{k}", o[k])
              next if x.nil?
              if ok.include?(x)
                r[k] = x
              else
                problem("#{setting} #{k}", "must be #{ok.map { |y| ":#{y}" }.join(", ")}, got #{x.inspect}")
              end
            end
            @values["ssh_agent"] = r
          end
        end
      when "mcp"
        # The machine's guest agent serves an MCP endpoint (`wei-agent mcp`) to an AI agent inside it (docs/introspection.md). It lists no
        # tool until a person grants some. Unset says nothing: it is on when `introspection` asks for something.
        @values["mcp"] = want_bool(setting, v) unless v.nil?
      when "introspection"
        # What the machine's AI agent asks to use of the host's MCP tools: "logs_search", "observe@environment", or a hash
        # { tool: "usage_get", scope: :machines, machines: ["db"] }. These are requests: the daemon shows them to a person (or, if it is
        # configured to honor them, grants what it may); they never grant by themselves.
        unless v.nil?
          reqs = []
          (v.is_a?(Array) ? v.flatten : [v]).each do |e|
            if e.is_a?(Hash)
              o = check_options(setting, e, %w[tool scope machines])
              t = want_str("#{setting} tool", o["tool"])
              if t.nil?
                problem("#{setting} tool", "is needed: the name of a tool or a group")
                next
              end
              r = { "tool" => t }
              sc = want_str("#{setting} scope", o["scope"])
              r["scope"] = sc unless sc.nil?
              ms = want_strs("#{setting} machines", o["machines"])
              r["machines"] = ms unless ms.nil?
              reqs << r
            elsif (t = want_str(setting, e))
              t, sc = t.split("@", 2)
              r = { "tool" => t }
              r["scope"] = sc unless sc.nil?
              reqs << r
            end
          end
          @values["introspection"] = reqs
        end
      when "certificates"
        # The machine wants to hold certificates for its own names (`<machine>.<zone>`) and, as a list, for the names it adds: `true`, "api"
        # or ["api", "db"]. A request for a person to adopt (docs/egress.md, "Certificates for the machines"); it never grants by itself.
        unless v.nil? || v == false
          names = []
          unless v == true
            ns = want_strs(setting, v.is_a?(Array) ? v.flatten : v)
            names = ns unless ns.nil?
          end
          @values["certificates"] = { "names" => names }
        end
      when "gossip"
        # The machine's Gossip settings (docs/gossip.md): `:https` (the default) or `:mount` (the shared mount; a container only) as a name, or a hash
        # { transport: :mount, gather: :interval, interval: 300, paths: ["/srv/app", { path: "/srv/api", name: "api", notes: [:memory], private: [:memory] }],
        # notes: [{ path: "/home/dev/diary", name: "diary", private: true }] }. A request: the daemon puts it in force when the Gossip plugin is on.
        unless v.nil?
          t = v
          g = {}
          empty = false
          if v.is_a?(Hash)
            o = check_options(setting, v, %w[transport gather interval paths notes])
            empty = o.empty?
            t = o["transport"]
            gather_request(setting, o, g)
          end
          t = want_str("#{setting} transport", t)
          if empty
            problem("#{setting} transport", "is needed: https or mount")
          elsif !t.nil? && !%w[https mount].include?(t)
            problem("#{setting} transport", "is #{t.inspect}: https or mount")
          else
            g["transport"] = t unless t.nil?
            @values["gossip"] = g unless g.empty?
          end
        end
      when "tailnet_funnel"
        # The machine asks for Tailscale Funnel: its port N public on the internet at the tailnet name (public port 443), or a hash
        # { port: 3000, public: 8443 } (public: 443, 8443 or 10000), or a list. An ask, which a person allows by typing the public address:
        # nothing is public until then (docs/tailscale.md, "Funnel").
        unless v.nil? || v == false
          asks = []
          (v.is_a?(Array) ? v.flatten : [v]).each do |e|
            if e.is_a?(Hash)
              o = check_options(setting, e, %w[port public])
              mp = want_int("#{setting} port", o["port"])
              if mp.nil?
                problem("#{setting} port", "is needed: the machine's port that the public port reaches") if o["port"].nil?
                next
              end
              pub = o["public"].nil? ? 443 : want_int("#{setting} public", o["public"])
              next if pub.nil?
            else
              mp = want_int(setting, e)
              next if mp.nil?
              pub = 443
            end
            unless [443, 8443, 10_000].include?(pub)
              problem("#{setting} public", "must be 443, 8443 or 10000 (the ports that Funnel serves), not #{pub}")
              next
            end
            unless mp.between?(1, 65_535)
              problem("#{setting} port", "must be a port from 1 to 65535, not #{mp}")
              next
            end
            if asks.any? { |a| a["public_port"] == pub }
              problem("#{setting} public", "#{pub} is asked for twice: one public port reaches one machine port")
              next
            end
            asks << { "public_port" => pub, "machine_port" => mp }
          end
          @values["tailnet_funnel"] = asks unless asks.empty?
        end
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
      @env_volumes = []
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
      @wei = WeiProxy.new(self)
    end

    attr_reader :winrm, :winssh, :nfs, :push, :tailnet, :tailscale

    # config.wei is for the whole Vagrantfile; inside a machine's block it is refused (and what it says is dropped).
    def wei
      return @wei if @kind == :root
      problem("config.wei", "is for the whole Vagrantfile: put it outside config.vm.define", U.user_loc)
      @wei_dropped ||= WeiProxy.new(Scope.new(:root, nil, true))
    end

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

    # config.volume "data", size: "2GiB", members: ["web", "worker-*"]
    # A volume of the environment, for the machines it names (a name, or a pattern with * and ?). It does what `i.volume` of a
    # machine does, for several machines at once; a machine that names it too keeps its own path, access and mount.
    def volume(name = nil, opts = nil, *_rest)
      loc = U.user_loc
      if @kind != :root
        problem("config.volume", "is for the whole Vagrantfile: put it outside config.vm.define, or use i.volume in the provider block", loc)
        return nil
      end
      p = IncusProvider.new(self)
      p.volume_record("config.volume", name, opts, loc, true)
      @env_volumes.concat(p.values["volumes"] || [])
      nil
    end

    def env_volumes
      @env_volumes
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
          "volumes" => root.env_volumes,
          "plugins" => @plugins.uniq,
          "wei_plugins" => root.wei.names,
          "wei_gossip_remotes" => root.wei.gossip_remotes,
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
          "telemetry_ebpf" => inc["telemetry_ebpf"],
          "auto_sign_in" => inc["auto_sign_in"],
          "agent_auto_update" => inc["agent_auto_update"],
          "isolation" => inc["isolation"],
          "peer_network" => inc["peer_network"],
          "peer_default" => inc["peer_default"],
          "peer_rules" => inc["peer_rules"],
          "egress" => inc["egress"],
          "egress_proxy_port" => inc["egress_proxy_port"],
          "egress_bytes_per_second" => inc["egress_bytes_per_second"],
          "egress_ask" => inc["egress_ask"],
          "egress_rules" => inc["egress_rules"],
          "volumes" => inc["volumes"],
          "parameters" => inc["parameters"],
          "ssh_agent" => inc["ssh_agent"],
          "mcp" => inc["mcp"],
          "introspection" => inc["introspection"],
          "certificates" => inc["certificates"],
          "gossip" => inc["gossip"],
          "tailnet_funnel" => inc["tailnet_funnel"],
          "usb" => inc["usb"],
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
