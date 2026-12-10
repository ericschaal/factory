export function toastTimeout(bad: boolean): number | null {
  return bad ? null : 5000;
}
