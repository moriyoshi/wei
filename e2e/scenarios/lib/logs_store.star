# For the scenarios of a real Incus only: a scenario that loads this must say requires("daemon-config").

def logs_store_on():
    """The memory log store, for scenarios that don't test the real one (the default, `plugin`, keeps the logs in the plugin imbh of
    the environment once it is turned on, and answers "no log store" until then; see lib/logs_plugin.star for the real one).
    The next env_reset, or the end of the scenario, brings the default configuration back."""
    daemon_config("logs:\n  store: memory\n")
    wait_ready()
