"""Run the old CLI's own config code on $CLOUDINARY_HOME, for the Go interoperability test.

    python -I oldcli_config.py <old CLI source> list
        print {"names": [...], "default": ..., "listed": [...]} as JSON, from load_config,
        user_config_names, get_default_config_name and config_listing.list_configs
    python -I oldcli_config.py <old CLI source> save <name> <address>
        save_named_config(name, address); print its result

Sockets are disabled before the old CLI is imported, so it cannot reach the network.
"""
import json
import socket
import sys


def _no_network(*_args, **_kwargs):
    raise RuntimeError("network disabled")


socket.socket.connect = _no_network
socket.create_connection = _no_network
sys.path.insert(0, sys.argv[1])

from cloudinary_cli.utils import config_utils as cu  # noqa: E402
from cloudinary_cli.utils import config_listing as cl  # noqa: E402

action = sys.argv[2]
if action == "list":
    cfg = cu.load_config()
    print(json.dumps({
        "names": cu.user_config_names(cfg),
        "default": cu.get_default_config_name(),
        "listed": [row["name"] for row in cl.list_configs() if row.get("source") == "saved"],
        "listed_default": [row["name"] for row in cl.list_configs() if row.get("default")],
    }))
elif action == "save":
    print(cu.save_named_config(sys.argv[3], sys.argv[4]))
else:
    sys.exit("unknown action " + action)
