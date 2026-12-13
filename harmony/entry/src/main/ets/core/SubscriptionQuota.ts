// Display metadata only. The Hub owns the account id, grouping and quota calculations.
export function quotaAccountLabel(raw: Object | null | undefined): string {
  if (typeof raw !== 'string' || raw.length > 128) return '';
  const label = raw.replace(/[\u0000-\u0020\u007f-\u009f\u2028\u2029]+/g, ' ').trim();
  // The wire limit is 128 UTF-8 bytes. Reject malformed or oversized labels rather
  // than displaying an ambiguous prefix shared by two different accounts.
  try {
    return encodeURIComponent(label).replace(/%[0-9A-F]{2}/g, 'x').length <= 128 ? label : '';
  } catch (_) {
    return '';
  }
}

export function quotaAccountTitle(name: string, plan: string, label: string): string {
  // Older collectors may put the account itself in name. Keep their separate plan line.
  const tier = plan.trim();
  if (!label || !tier || name.toLowerCase().includes(tier.toLowerCase())) return name;
  return (name + ' ' + tier).trim();
}
