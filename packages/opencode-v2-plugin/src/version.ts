// Version checks for the OpenCode v2 shim. The plugin ships in lockstep with
// the binary, so it accepts exactly one contract version, and only a v2 host.
// A mismatch fails at startup with a message that names what was detected,
// because a silent mismatch would register tools the host cannot call.

export const SUPPORTED_CONTRACT_VERSIONS = ["1.10.0"] as const;

export function checkContractVersion(detected: string): void {
  if ((SUPPORTED_CONTRACT_VERSIONS as readonly string[]).includes(detected)) {
    return;
  }
  throw new Error(
    `antakarsa contract mismatch: the plugin supports ${SUPPORTED_CONTRACT_VERSIONS.join(", ")} but the binary reports "${detected}". Install a matching antakarsa and plugin version.`,
  );
}

export function checkHostVersion(raw: string): void {
  const major = Number.parseInt(raw, 10);
  if (major === 2) {
    return;
  }
  if (major === 1) {
    throw new Error(
      `OpenCode v2 is required: detected version "${raw}". This plugin does not support OpenCode v1.`,
    );
  }
  throw new Error(`Unsupported OpenCode version "${raw}". OpenCode v2 is required.`);
}
