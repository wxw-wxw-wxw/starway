/** Tab-scoped recovery is private data, not credentials or a login source. */
export const REVIEW_RECOVERY_KEY = 'starway.review-recovery.v1'
const resets = new Set<() => void>()

export function onPrivateIdentityReset(reset: () => void): void {
  resets.add(reset)
}

/** Also runs when no review page is mounted; late callbacks are invalidated. */
export function clearPrivateRecovery(preserveSaved = false): void {
  try {
    if (!preserveSaved) window.sessionStorage.removeItem(REVIEW_RECOVERY_KEY)
  } catch {
    // The recovery reader still checks the authoritative account before use.
  }
  for (const reset of resets) reset()
}
