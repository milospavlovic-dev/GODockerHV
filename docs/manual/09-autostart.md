# 9. Autostart

Autostart brings VMs back after the host or Docker restarts, in the order
you choose, with a pause between them. For example: first the domain
controller, then 60 s later the servers that need it.

## Turning it on

- Tick **Autostart** in the VM's row. The VM goes to the end of the
  host's list.
- **Autostart** in the host bar shows the list for that host:
  - **▲** and **▼** change the order;
  - **Wait before next**: seconds to wait after this VM before starting
    the next one (0–3600);
  - **Save**.

## Which VMs start

Only the VMs that were **running** when the host or Docker went down. A
VM you stopped by hand stays stopped after a reboot, even with autostart
on. The same as Docker's `unless-stopped`, but in order.

Upgrading GODockerHV doesn't start anything: the VMs that were running
are still running.

## How it works

The `godockerhv-autostart` container on the host starts the VMs, so it
works without the app running. It exists while at least one VM on the
host has autostart on.

It also checks each VM's twin before starting it (a VM with the same
Local IP or MAC already running on that host); such a VM is skipped and
the reason goes to its log (`docker logs godockerhv-autostart`). VMs on
other hosts are not checked.

## Remote hosts

- With GODockerHV installed there: the same as on this machine.
- Without it: the checkbox still works, but all such VMs start at once
  when Docker starts, in no particular order. The **Autostart** dialog
  can't save an order there.

A restored VM never starts with the host until you turn autostart on for
it.
