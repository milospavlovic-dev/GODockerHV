import { showAlert } from "./notice.js";
import { callAPIJSON } from "../api.js";
import { vmURL } from "../format.js";

const vncPasswordDialog = document.getElementById("vnc-password-dialog");
const vncPasswordVmName = document.getElementById("vnc-password-vm-name");
const vncPasswordValue = document.getElementById("vnc-password-value");
const vncPasswordCopyBtn = document.getElementById("vnc-password-copy-btn");
const vncPasswordCloseBtn = document.getElementById("vnc-password-close-btn");

export async function showVNCPassword(vm) {
  const name = vm.name;
  try {
    const { password } = await callAPIJSON(vmURL(vm, "/vnc-password"));
    vncPasswordVmName.textContent = name;
    vncPasswordValue.value = password;
    vncPasswordDialog.showModal();
  } catch (err) {
    showAlert(`Failed to get VNC password for ${name}: ${err.message}`);
  }
}

vncPasswordCopyBtn.addEventListener("click", async () => {
  try {
    await navigator.clipboard.writeText(vncPasswordValue.value);
    vncPasswordCopyBtn.textContent = "Copied!";
  } catch {
    vncPasswordValue.select();
    document.execCommand("copy");
    vncPasswordCopyBtn.textContent = "Copied!";
  }
  setTimeout(() => (vncPasswordCopyBtn.textContent = "Copy"), 1500);
});

vncPasswordCloseBtn.addEventListener("click", () => vncPasswordDialog.close());
