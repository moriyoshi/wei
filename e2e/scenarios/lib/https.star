# Reaching the daemon through incusd, with an Incus client certificate.

load("lib/bootstrap.star", "INCUSOS_API_ONLY")

ADDR = "127.0.0.1:8443"

def trusted_client(name):
    """Resets the environment with the IncusOS API and Incus's HTTPS listener,
    makes a client certificate, trusts it, and returns the name of an API
    client that uses it (for client=...). Where Incus may not be reset (the
    host target) the machine's own Incus is used as it is, and must already
    serve the API and listen on ADDR; the scenario is skipped if it doesn't."""
    osapi_environment(https = ADDR, daemon_config = INCUSOS_API_ONLY)
    wait_ready()
    cert = client_cert(name)
    incus("config", "trust", "add-certificate", cert["cert_file"], "--name", "e2e-" + RUN_ID + "-" + name)
    on_cleanup("incus config trust remove %s; true" % cert["fingerprint"])
    server_cert = incus_query("/1.0")["environment"]["certificate"]
    api_client(name, ADDR, cert = cert, server_cert = server_cert)
    return name
