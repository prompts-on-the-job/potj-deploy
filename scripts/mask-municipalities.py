#!/usr/bin/env python3
"""Print GitHub Actions mask commands for every value in a municipality list,
so the public deploy log shows *** instead. Run it only in a workflow: the
runner takes the commands out of the log.

Usage: scripts/mask-municipalities.py FILE
"""

import sys

import yaml

# Not private, and masking them would make the log unreadable.
PLAIN = {"oidc", "saml", "clientSecret", "openid", "email", "profile"}


def values(node):
    if isinstance(node, dict):
        for value in node.values():
            yield from values(value)
    elif isinstance(node, list):
        for value in node:
            yield from values(value)
    elif isinstance(node, (str, int)) and not isinstance(node, bool):
        yield str(node)


def masks(data):
    found = set()
    for entry in data["municipalities"]:
        for value in values(entry):
            # As written, in lower case, and as in a schema or variable name.
            name = value.replace("-", "_")
            found |= {value, value.lower(), name, name.upper()}
    return sorted(value for value in found if value.strip() and value not in PLAIN)


if __name__ == "__main__":
    with open(sys.argv[1], encoding="utf-8") as file:
        for value in masks(yaml.safe_load(file)):
            escaped = value.replace("%", "%25").replace("\r", "%0D")
            print("::add-mask::" + escaped.replace("\n", "%0A"))
