export const SUPPORTED_CONTRACT_VERSIONS = ["1.10.0"] as const;

export function checkContractVersion(detected: string): void {
  const supported: readonly string[] = SUPPORTED_CONTRACT_VERSIONS;
  if (!supported.includes(detected)) {
    throw new Error(
      `Unsupported contract version: detected "${detected}", supported ${SUPPORTED_CONTRACT_VERSIONS.join(", ")}`,
    );
  }
}
