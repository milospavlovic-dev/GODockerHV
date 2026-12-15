# Security

## Reporting a problem

Please report security problems privately, not in a public issue: use
**Report a vulnerability** on the repository's **Security** tab. Describe
what you found, how to reproduce it, and which version you tested
(`dockerhv --version`).

## Supported versions

Only the latest release gets fixes.

## What the app can do

GODockerHV controls Docker, so it can do anything root can do on the
machines it manages. Keep that in mind when you deploy it:

- **Desktop mode** listens on `127.0.0.1` only and has no login. Anyone
  who can run programs as your user on that machine can use it.
- **Server mode** listens on all addresses, over HTTPS, and requires a
  login (admin or operator). Never make its port reachable from the
  internet; from outside, use a VPN.
- A remote host added with a password is reached over SSH. Its host key
  is pinned on the first connection (`ssh_known_hosts` next to
  `config.json`), and the password is never sent to a host that shows a
  different key.
- In server mode, the API port of a k3s cluster's server VM is published
  on all addresses, so `kubectl` works from users' own machines. The API
  still requires the kubeconfig's client certificate, and only admins can
  download the kubeconfig.
