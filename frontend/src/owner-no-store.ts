// A private gateway can add "private" to the app's no-store response.
// Accept only these distinct, unqualified directives and HTTP space/tab.
export function hasOwnerNoStore(value: string | null): boolean {
  return value !== null && /^[ \t]*(?:no-store(?:[ \t]*,[ \t]*private)?|private[ \t]*,[ \t]*no-store)[ \t]*$/i.test(value);
}
