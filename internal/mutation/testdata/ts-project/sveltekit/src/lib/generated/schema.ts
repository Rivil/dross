// Stands in for generated code. The sub-project's stryker config excludes
// src/lib/generated/** with a negation, so a changed file here must be
// reported as excluded by the config, never mutated.

export const schemaVersion = 3;

export function isCurrent(version: number): boolean {
  return version === schemaVersion;
}
