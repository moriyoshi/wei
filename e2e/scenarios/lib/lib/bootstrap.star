# The daemon configuration that turns bootstrap on, as the WSL image uses it.

BOOTSTRAP = """incusos_api: true
bootstrap: true
storage:
  pool: local
  path: /var/lib/wei-storage/pool
"""

# Only the IncusOS-compatible API, with bootstrap still off.
INCUSOS_API_ONLY = "incusos_api: true\n"

def managed_networks():
    return sorted([n["name"] for n in incus_query("/1.0/networks?recursion=1") if n["managed"]])
