class SocketError < StandardError; end

class BasicSocket < IO; end

class Socket < BasicSocket
  AF_UNSPEC = 0
  AF_INET = 2
  AF_INET6 = 10
  PF_UNSPEC = 0
  PF_INET = 2
  PF_INET6 = 10

  def self.gethostname
    Host.rpc("hostname")
  end

  def self.ip_address_list
    Host.missing!("Socket.ip_address_list")
  end
end
