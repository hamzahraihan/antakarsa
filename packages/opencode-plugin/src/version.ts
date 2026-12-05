export const SUPPORTED_CONTRACT_VERSIONS = ["1.10.0"] as const;

export function checkContractVersion(detected: string): void {
  const supported: readonly string[] = SUPPORTED_CONTRACT_VERSIONS;
  if (!supported.includes(detected)) {
    throw new Error(
      `Unsupported contract version: detected "${detected}", supported ${SUPPORTED_CONTRACT_VERSIONS.join(", ")}`,
    );
  }
}

export function checkHostVersion(raw: string): void {
  const major = Number.parseInt(raw, 10);
  if (major === 1) {
    return;
  }
  if (major >= 2) {
    throw new Error(
      `OpenCode v2 is not supported yet: detected version "${raw}". Use OpenCode v1 instead.`,
    );
  }
  throw new Error(`Unsupported OpenCode version "${raw}". Use OpenCode v1 instead.`);
}
