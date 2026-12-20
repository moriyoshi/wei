# For the scenarios of a real Incus only: a scenario that loads this must say requires("daemon-config").

def logs_store_on():
    """The memory log store, for scenarios that don't test the real one (the default, `auto`, uses the store program of
    the package wei-logs when it is installed, and answers "not installed" when it isn't; see lib/logs_remote.star
    for the real one). The next env_reset, or the end of the scenario, brings the default configuration back."""
    daemon_config("logs:\n  store: memory\n")
    wait_ready()
