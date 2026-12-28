# 7. Networks

A VM's network is chosen in the **Network** column of its row (the VM
must be stopped). **Networks** in the host bar adds your own networks;
**Network map** shows which VM is on which network and who can reach it.

| Network | Address | Reachable from this machine | Reachable from the LAN | Where |
|---|---|---|---|---|
| **Docker** | private, from QEMU | through its ports | no | any host |
| your own network | Docker, plus a second card shared with other VMs | through its ports | no | any host |
| **Local network** | from your DHCP server | through its ports only | yes, at its LAN address | this machine, wired |
| **Local IP** | static, set by you | yes, at its address | yes, at its address | this machine, or a host with GODockerHV |

Changing the network never changes the VM's MAC address or UUID.

## Docker (default)

The VM is isolated. It reaches the internet through the host, and is
reached only through its ports (console, VNC, RDP, SSH). The guest gets
its address over DHCP; nothing to set up.

## Your own networks

For VMs that must talk to each other, e.g. a domain controller and its
clients.

1. **Networks** → **Network name**, keep the suggested **Multicast
   address** and **Port** → **Add new network**.
2. Set the network on each VM that should be on it.

Each VM gets a second network card on that private segment; the first
card stays on Docker and keeps the internet. There's no DHCP on the
private segment: give each guest a static address with **no gateway and
no DNS** (e.g. 192.168.50.1/24 and 192.168.50.2/24), so the internet
still goes through the first card.

Only VMs on the same host share a network.

## Local network

The VM is like a physical computer on your LAN: its own MAC on the
switch, an address from your DHCP server, and it sees LAN broadcasts
(network discovery, printers).

- Only on this machine, and only over a wired connection (Wi-Fi doesn't
  allow a second MAC address).
- Other devices reach the VM at its LAN address. This machine can't: it
  reaches the VM only through its ports on `127.0.0.1`. That is a Linux
  limit (macvlan). Use **Local IP** if this machine must reach the VM by
  address.

## Local IP

A static address in one of the host's networks. The host, the LAN and the
gateway all reach the VM at that address, and the VM's traffic leaves
through that gateway. The host routes it, so no new MAC appears on the
switch and the VM doesn't see LAN broadcasts.

Nothing hands out the address: you choose it and set it in the guest by
hand, like on a physical server. If you don't know which address and
gateway to use, ask whoever runs the network.

1. Install the guest on **Docker** first, then stop it.
2. Choose **Local IP** in the **Network** column. Type the **IP address**
   and **gateway** and click **Save**. It is refused if:
   - the address isn't in one of the host's networks;
   - another VM already uses it;
   - something on the network already answers at that address.
3. The dialog shows what to set in the guest; **Copy** copies it:
   - the network card with the shown MAC: the IP address, netmask,
     gateway and your network's DNS servers;
   - the other card (10.0.2.x), which only carries the console, RDP and
     SSH ports from the host: 10.0.2.15/24, **no gateway and no DNS**.
4. Start the VM and set the network in the guest.

A Local IP guest can't send with any other source address: the host lets
out only the VMs' own and shared addresses, only through their gateway.

### Shared addresses

Some addresses belong to a group of VMs and move between them: a Windows
failover cluster's own address, an availability group listener, a
keepalived virtual IP. The host doesn't know such an address until you
tell it, so the VMs reach it but the host and the LAN don't.

1. Click **Networks** and find **Shared addresses of Local IP VMs**.
2. Type the **IP address**, tick the VMs that share it and click **Save
   address**. The VMs keep running; nothing is changed in them.

The host then routes the address to these VMs while at least one of them
runs, also after a reboot. Whichever VM holds the address answers, so a
failover needs no change here. **Edit** changes the VMs or the name;
**Remove** takes the address away from the host.

An address is refused if it's outside the VMs' network, is the host's or
the gateway's, belongs to a VM, or something else on the network already
answers at it. The VMs must be on **Local IP** with the same gateway, on
this host.

A cluster name in DNS works from a computer only if that computer asks the
DNS server that knows it (for Windows, the domain controller); the address
itself always works.

### On other hosts and in Windows

On a remote host, Local IP needs GODockerHV installed on that host,
because the host's own GODockerHV sets up the routing (the
`godockerhv-netd` container).

**Windows guests**: if you turn the 10.0.2.x card off in Windows, RDP
through `127.0.0.1` stops working; RDP to the VM's own address and noVNC
still work. Turn that card back on before moving the VM back to
**Docker**, or the guest has no network.

## On a remote host

The **Network** column of a remote host's VM offers that host's own
networks: the ones its own GODockerHV made (e.g. a cluster's private
network) and the ones you add here with **Networks**. **Local network** for a VM on
a remote host is chosen in that host's own GODockerHV, which knows its
LAN card; here it shows as **Local network (set it in that host's own
GODockerHV)**. **Local IP** works as above when GODockerHV is installed
there.

A VM can also join a stack's network next to its own; see
[VMs on a stack's network](12-stacks.md#vms-on-a-stacks-network).

Host networking (bridges, NetworkManager, netplan) is never changed. What
GODockerHV adds (routes, proxy ARP, firewall rules) carries its own marks,
is restored after a reboot or a firewall reload, and is removed when the
VM stops.
