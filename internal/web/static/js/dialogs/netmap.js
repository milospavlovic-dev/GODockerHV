import { callAPIJSON } from "../api.js";
import { vmAddress } from "../format.js";

const SVG_NS = "http://www.w3.org/2000/svg";
const COL_W = 240;
const GAP = 24;
const LAN_Y = 16;
const LAN_H = 44;
const HOST_Y = 104;
const HOST_H = 56;
const HOST_W = 260;
const NET_Y = 220;
const NET_H = 72;
const VM_Y = NET_Y + NET_H + 28;
const VM_H = 44;
const VM_GAP = 12;
const STACK_GAP = 56; // room above the stacks for the VM→stack lines
const STACK_LINE = 17;
const STACK_MAX_ROWS = 6;

const dialog = document.getElementById("netmap-dialog");
const hostEl = document.getElementById("netmap-host");
const svgHolder = document.getElementById("netmap-svg");
const openBtn = document.getElementById("netmap-btn");
const closeBtn = document.getElementById("netmap-close-btn");

// What each kind of network means for reaching its VMs — the reason this
// map exists: the four kinds look alike in the table but behave differently.
function describe(net) {
  if (net.name === "Docker") {
    return { kind: "docker", sub: "NAT, isolated", reach: "host: published ports only" };
  }
  if (net.name === "Local network") {
    return { kind: "lan", sub: `macvlan on ${net.iface || "?"}`, reach: "on the LAN; host can't reach it" };
  }
  if (net.name === "Local IP") {
    return { kind: "localip", sub: "routed through the host", reach: "on the LAN; host reaches it" };
  }
  if (net.builtin === false && net.mcast_addr) {
    return { kind: "custom", sub: `VM↔VM, ${net.mcast_addr}:${net.mcast_port}`, reach: "VMs see each other; host: ports only" };
  }
  return { kind: "unknown", sub: "network no longer defined", reach: "" };
}

function vmLine(vm, kind, node) {
  if (kind === "localip" && vm.local_ip) return `${vm.local_ip}${vm.local_gw ? ` · gw ${vm.local_gw}` : ""}`;
  if (kind === "lan") return "LAN address from your DHCP";
  const ports = [vm.rdp_port && `RDP ${vm.rdp_port}`, vm.ssh_port && `SSH ${vm.ssh_port}`].filter(Boolean).join(" · ");
  const host = vmAddress({}, node).text;
  return ports ? `${host} ${ports}` : `ports on ${host}`;
}

function el(tag, attrs, text) {
  const e = document.createElementNS(SVG_NS, tag);
  for (const [k, v] of Object.entries(attrs || {})) e.setAttribute(k, v);
  if (text !== undefined) e.textContent = text;
  return e;
}

function box(svg, x, y, w, h, cls, lines) {
  svg.appendChild(el("rect", { x, y, width: w, height: h, rx: 6, class: cls }));
  lines.forEach((l, i) => {
    svg.appendChild(el("text", { x: x + 10, y: y + 18 + i * 17, class: l.cls || "" }, l.text));
  });
}

function link(svg, x1, y1, x2, y2, dashed) {
  const midY = (y1 + y2) / 2;
  svg.appendChild(el("path", {
    d: `M${x1},${y1} V${midY} H${x2} V${y2}`,
    class: dashed ? "netmap-link netmap-link-dashed" : "netmap-link",
  }));
}

// stackBoxes lists the compose stacks of one host, plus any stack a VM is
// linked to that isn't there now (taken down or deleted), so its line
// still has somewhere to go.
function stackBoxes(stacks, vms) {
  const boxes = new Map();
  for (const s of stacks) {
    if (!s.compose) continue;
    boxes.set(s.name, { name: s.name, state: s.state, containers: s.containers || [], nets: new Set() });
  }
  for (const vm of vms) {
    for (const l of vm.stack_links || []) {
      if (!boxes.has(l.stack)) boxes.set(l.stack, { name: l.stack, state: "missing", containers: [], nets: new Set() });
      boxes.get(l.stack).nets.add(l.network);
    }
  }
  return [...boxes.values()].sort((a, b) => a.name.localeCompare(b.name));
}

function stackLines(st) {
  const lines = [{ text: st.name, cls: "netmap-title" }];
  if (st.state === "missing") {
    lines.push({ text: "not deployed", cls: "netmap-dim" });
  }
  if (st.nets.size) lines.push({ text: [...st.nets].join(", "), cls: "netmap-dim" });
  const ports = st.containers.flatMap((c) => (c.ports || []).filter((p) => p.public).map((p) => `${p.public}→${p.private}`));
  if (ports.length) lines.push({ text: `host ports ${[...new Set(ports)].join(" ")}`, cls: "netmap-dim" });
  const shown = st.containers.slice(0, STACK_MAX_ROWS);
  for (const c of shown) {
    lines.push({ text: `${c.service || c.name} · ${c.image}`, cls: c.state === "running" ? "" : "netmap-dim" });
  }
  if (st.containers.length > shown.length) {
    lines.push({ text: `+${st.containers.length - shown.length} more`, cls: "netmap-dim" });
  }
  return lines;
}

function render(node, info, nets, vms, stacks) {
  const groups = new Map(nets.map((n) => [n.name, { net: n, vms: [] }]));
  for (const vm of vms) {
    const name = vm.network || "Docker";
    if (!groups.has(name)) groups.set(name, { net: { name, builtin: false }, vms: [] });
    groups.get(name).vms.push(vm);
  }
  // Local network goes last: its line comes straight down from the LAN, so
  // at the right edge it doesn't cross the host box.
  const cols = [...groups.values()].sort((a, b) => (a.net.name === "Local network") - (b.net.name === "Local network"));

  const tallest = Math.max(1, ...cols.map((c) => c.vms.length));
  const sts = stackBoxes(stacks, vms);
  const stackY = VM_Y + tallest * (VM_H + VM_GAP) + STACK_GAP;
  const stackH = sts.map((st) => 10 + stackLines(st).length * STACK_LINE);
  const width = Math.max(Math.max(cols.length, sts.length) * (COL_W + GAP) + GAP, HOST_W + 2 * GAP);
  const height = sts.length ? stackY + Math.max(...stackH) + 8 : VM_Y + tallest * (VM_H + VM_GAP) + 8;
  const svg = el("svg", { width, height, viewBox: `0 0 ${width} ${height}`, class: "netmap" });

  const primary = info.addrs.find((a) => a.iface === info.default_iface) || info.addrs[0];
  const lanText = primary ? `LAN ${primary.cidr}` : "LAN";
  box(svg, GAP, LAN_Y, width - 2 * GAP, LAN_H, "netmap-lan", [
    { text: `${lanText}${info.gateway ? ` — gateway ${info.gateway}` : ""}`, cls: "netmap-title" },
  ]);

  const hostX = (width - HOST_W) / 2;
  box(svg, hostX, HOST_Y, HOST_W, HOST_H, "netmap-host", [
    { text: info.hostname || "this host", cls: "netmap-title" },
    { text: primary ? `${primary.ip} on ${primary.iface}` : "no LAN address", cls: "netmap-dim" },
  ]);
  link(svg, width / 2, LAN_Y + LAN_H, width / 2, HOST_Y, false);

  const vmPos = new Map(); // VM name → where its box is, for the stack lines
  cols.forEach((col, i) => {
    const x = GAP + i * (COL_W + GAP);
    const d = describe(col.net);
    box(svg, x, NET_Y, COL_W, NET_H, `netmap-net netmap-net-${d.kind}${col.vms.length ? "" : " netmap-empty"}`, [
      { text: col.net.name, cls: "netmap-title" },
      { text: d.sub, cls: "netmap-dim" },
      { text: d.reach, cls: "netmap-dim" },
    ]);
    if (d.kind === "lan") {
      link(svg, x + COL_W - 24, LAN_Y + LAN_H, x + COL_W - 24, NET_Y, false);
    } else {
      link(svg, width / 2, HOST_Y + HOST_H, x + COL_W / 2, NET_Y, d.kind !== "localip");
    }

    if (!col.vms.length) {
      svg.appendChild(el("text", { x: x + 10, y: VM_Y + 18, class: "netmap-dim" }, "no VMs"));
      return;
    }
    if (d.kind === "custom" && col.vms.length > 1) {
      // The segment the VMs share: they reach each other over it.
      svg.appendChild(el("line", { x1: x + 6, y1: VM_Y + VM_H / 2, x2: x + 6, y2: VM_Y + (col.vms.length - 1) * (VM_H + VM_GAP) + VM_H / 2, class: "netmap-link" }));
    }
    svg.appendChild(el("line", { x1: x + COL_W / 2, y1: NET_Y + NET_H, x2: x + COL_W / 2, y2: VM_Y, class: "netmap-link" }));
    col.vms
      .sort((a, b) => a.name.localeCompare(b.name))
      .forEach((vm, j) => {
        const y = VM_Y + j * (VM_H + VM_GAP);
        vmPos.set(vm.name, { x: x + 14, y: y + VM_H / 2 });
        box(svg, x + 14, y, COL_W - 14, VM_H, "netmap-vm", [
          { text: vm.name, cls: "netmap-title" },
          { text: vmLine(vm, d.kind, node), cls: "netmap-dim" },
        ]);
        svg.appendChild(el("circle", { cx: x + COL_W - 12, cy: y + 13, r: 5, class: vm.status === "running" ? "netmap-on" : "netmap-off" }));
      });
  });

  // Stacks along the bottom. A VM joined to one gets a line from the left
  // side of its box, down the column's margin, then across to the stack:
  // each stack has its own lane, so lines to different stacks don't merge.
  sts.forEach((st, k) => {
    const x = GAP + k * (COL_W + GAP);
    const down = st.state !== "running" && st.state !== "partly";
    box(svg, x, stackY, COL_W, stackH[k], `netmap-stack${down ? " netmap-empty" : ""}`, stackLines(st));
    svg.appendChild(el("circle", { cx: x + COL_W - 12, cy: stackY + 13, r: 5, class: st.state === "running" ? "netmap-on" : "netmap-off" }));
    const laneY = stackY - 12 - (k % 6) * 6;
    const cx = x + COL_W / 2 + (k % 6) * 6 - 15;
    for (const vm of vms) {
      if (!(vm.stack_links || []).some((l) => l.stack === st.name)) continue;
      const p = vmPos.get(vm.name);
      if (!p) continue;
      const gx = p.x - 10;
      svg.appendChild(el("path", {
        d: `M${p.x},${p.y} H${gx} V${laneY} H${cx} V${stackY}`,
        class: "netmap-link netmap-link-stack",
      }));
    }
  });
  return svg;
}

openBtn.addEventListener("click", () => openNetmap());

let opened = 0;

// openNetmap draws nodeName's networks, the local machine's by default.
// A remote host's map shows "Local network" (local node only) and "Local IP"
// (only where GODockerHV is installed) just when a VM there uses one.
export async function openNetmap(nodeName) {
  svgHolder.textContent = "Loading…";
  hostEl.textContent = "";
  const mine = ++opened;
  dialog.showModal();
  try {
    const nodes = await callAPIJSON("/api/nodes");
    const node = nodes.find((n) => (nodeName ? n.name === nodeName : !n.ssh_host));
    if (!node) throw new Error(`host ${nodeName} is not known`);
    const name = node.name;
    const [nets, vms, containers] = await Promise.all([
      callAPIJSON(node.ssh_host ? `/api/networks?node=${encodeURIComponent(name)}` : "/api/networks"),
      callAPIJSON("/api/vms"),
      callAPIJSON("/api/containers"),
    ]);
    const info = await callAPIJSON(`/api/netmap?node=${encodeURIComponent(name)}`);
    if (mine !== opened) return; // opened for another host meanwhile
    const hostVMs = vms.filter((v) => v.node === name);
    const shown = node.ssh_host
      ? nets.filter((n) => (n.name !== "Local network" && n.name !== "Local IP") || hostVMs.some((v) => v.network === n.name))
      : nets;
    hostEl.textContent = info.hostname || name;
    const hostStacks = containers.filter((s) => s.node === name);
    svgHolder.replaceChildren(render(node, info, shown, hostVMs, hostStacks));
  } catch (err) {
    if (mine === opened) svgHolder.textContent = `Failed to load: ${err.message}`;
  }
}

closeBtn.addEventListener("click", () => dialog.close());
