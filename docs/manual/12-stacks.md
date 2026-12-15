# 12. Containers and stacks

Each host section has two tabs: **VMs** and **Stacks**. **Stacks** lists
the host's Docker containers, grouped by Compose project; a container
that isn't part of a project gets a row of its own. An admin always sees
the tab; an operator sees it once the host runs a container that isn't
one of GODockerHV's own.

A row shows the stack's state, its containers (▾ unfolds them), the
published ports, and the CPU and memory it uses. A **⚠** mark (e.g.
`privileged`, `host network`) means the containers get the host itself:
run such software only if you trust it.

## Three kinds of rows

| Row | What it is | What you can do |
|---|---|---|
| your stack | a stack in the host's **Stacks folder**, made here | everything below |
| other containers | a Compose project or a container started some other way | Start, Stop, Restart, Log |
| **Locked** | GODockerHV's own helpers (`godockerhv-netd`, …) | nothing; they are needed by the VMs |

## The Stacks folder

Your stacks live in one folder per host: each stack is a subfolder with
its `compose.yaml` and its data (`./data`). Set it once with **Set Stacks
folder…** in the tab's toolbar. Put it on a data disk, not the system
disk; the folder is made if it doesn't exist.

Stacks need `docker compose` on the host (the Debian/Ubuntu package
`docker-compose-plugin`). Without it, **New stack** stays disabled and the
toolbar says so.

## A new stack

**New stack** opens the editor:

1. **Name**: the stack's folder; lower case, digits, `-` and `_`.
2. Either fill in **Simple form (one container)**:
   - **Find an image on Docker Hub**: type e.g. `nginx` and **Search**,
     then pick an image and a version (tag);
   - **Ports**: `host:container`, one per line, e.g. `8080:80`;
   - **Environment**: `NAME=value`, one per line;
   - **Data folder in the container**: kept in `./data` next to
     `compose.yaml` (for a web server, the site's files go there);

   and click **Write compose.yaml below**, or paste your own compose file
   into the **compose.yaml** box.
3. **Save** only writes the file; **Save and deploy** also starts it.

The output of `docker compose` is shown while it runs.

## Working with a stack

| Button | What it does |
|---|---|
| ▶ (stack is down) | **Deploy**: creates and starts its containers |
| ▶ ■ ↻ | Start, Stop, Restart every container |
| **Update** | pulls newer images and recreates what changed; the images it ran before are kept |
| **Rollback** | goes back to the images it ran before the last **Update** |
| Log | the containers' output; pick a container at the top |
| Edit | changes `compose.yaml`; **Save and deploy** applies it |
| Delete | **Take down** or **Delete with data** (see below) |

**Delete** asks which one you mean:

- **Take down**: its containers and networks are removed; the folder with
  `compose.yaml` and the data stays, and ▶ (Deploy) brings it back.
- **Delete with data**: the same, and the folder with **all** its data is
  deleted for good.

## VMs on a stack's network

A VM can join a stack's network next to its own, e.g. a Windows VM with
an ERP client and a database in a container.

1. In the VM's second row, **Stacks** → **Join a stack…** (later
   **Change…**).
2. Tick the stacks, and in **Ports open to the stacks** list the guest
   ports the containers may use besides 22 and 3389 (e.g. `1433, 8080`).
3. **Save**.

- From the guest, a container is `service.network`, e.g.
  `db.erp_default`. Plain `db` also works where the guest uses DNS search
  domains (Windows, desktop Linux; on a Linux server set `UseDomains=yes`
  in systemd-networkd).
- The guest must take its DNS server from DHCP (10.0.2.3). A DNS server
  typed in by hand, e.g. the router's, doesn't know the stack's names.
- The containers reach the VM by its name, on 22, 3389 and the ports you
  listed.

**Network map** draws these links as blue lines. A stack's row shows
**+ N VM** for the VMs on its network.

## Disk & clean

**Disk & clean…** in the toolbar is the same as **Clean** in the host bar
(see [Clean](04-everyday.md#clean)): it shows how much disk Docker takes
and removes what nothing uses. Tick **Also remove the images no container
uses** to free more; an image of a stack that is down is pulled again at
its next Deploy. The images kept for **Rollback** are never removed.

## Roles

In server mode an operator may start, stop and restart your stacks, run
**Update** and **Rollback**, and read the logs. Everything else (Stacks
folder, New stack, Edit, Deploy, Take down, Delete, other containers,
putting a VM on a stack) is for admins.
