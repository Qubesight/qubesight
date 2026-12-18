# Security policy

## Reporting a vulnerability

Please report security problems **privately**, not in a public issue or discussion.

1. Use GitHub's **private vulnerability reporting**: the *Security* tab of this repository, then *Report a vulnerability*.
2. Or write to **security@qubesight.io**. Encrypt sensitive details if you can; ask for a key in a first, content-free message.

Please include the affected version, how to reproduce the problem, the impact you see and, if you have one, a suggested
fix. Do not test against systems you do not own, and do not access or keep other people's data.

## What to expect

- An acknowledgement within 3 working days.
- A first assessment (confirmed, needs more information, or not a vulnerability) within 10 working days.
- A fix or a mitigation plan for confirmed problems, announced together with the report once a patched version is out.
  We credit reporters who want to be named.

## Supported versions

Security fixes are made for the latest released version. Older versions are fixed on request for customers with a
support agreement.

## Scope

In scope: the control plane, worker, gateway, updater, setup wizard, web UI, installer scripts and the container
definitions in this repository. Out of scope: vulnerabilities in third-party software we ship unmodified (report those
upstream; tell us if our configuration makes them exploitable), social engineering and denial of service by traffic volume.

## Hardening notes for operators

The product ships with TLS on by default, random secrets generated at install time and no default password. Patches are
signed and the updater refuses anything it cannot verify. See `docs/INSTALL.md`.
