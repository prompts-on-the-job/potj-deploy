#!/usr/bin/env python3
"""Check that every IdP client secret a municipality list names has a value in
Secret Manager. The platform stage creates such a secret empty and a person
writes the value; without it the realm config Job of the apps stage fails.

Usage: scripts/check-idp-secrets.py FILE PROJECT_ID   (env: SCW_SECRET_KEY)
"""

import json
import os
import sys
import urllib.parse
import urllib.request

import yaml

API = "https://api.scaleway.com/secret-manager/v1beta1/regions/nl-ams/secrets"


def get(url, **query):
    request = urllib.request.Request(
        f"{url}?{urllib.parse.urlencode(query)}",
        headers={"X-Auth-Token": os.environ["SCW_SECRET_KEY"]},
    )
    with urllib.request.urlopen(request, timeout=30) as response:
        return json.load(response)


def secret_names(data):
    return sorted(
        {
            entry["idp"]["clientSecretRef"]["name"]
            for entry in data["municipalities"]
            if ((entry.get("idp") or {}).get("clientSecretRef") or {}).get("name")
        }
    )


def has_value(name, project_id):
    found = get(API, project_id=project_id, name=name)["secrets"]
    return any(
        get(f"{API}/{secret['id']}/versions", status="enabled")["versions"]
        for secret in found
        if secret["name"] == name
    )


def main():
    path, project_id = sys.argv[1:]
    with open(path, encoding="utf-8") as file:
        names = secret_names(yaml.safe_load(file))
    missing = [name for name in names if not has_value(name, project_id)]
    if missing:
        print(
            f"::error::No value in Secret Manager for {len(missing)} IdP client"
            f" secret(s): {', '.join(missing)}. Write it (docs/runbooks/"
            "add-municipality.md step 5), then re-run the failed jobs."
        )
        return 1
    print(f"All {len(names)} IdP client secrets have a value")
    return 0


if __name__ == "__main__":
    sys.exit(main())
