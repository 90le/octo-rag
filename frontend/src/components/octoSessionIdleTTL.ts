export type IdleTTLUnit = 'minutes' | 'hours' | 'days';

export const MIN_OCTO_SESSION_IDLE_TTL_MINUTES = 5;
export const MAX_OCTO_SESSION_IDLE_TTL_MINUTES = 43200; // 30 days
export const DEFAULT_ENABLED_OCTO_SESSION_IDLE_TTL_HOURS = 4;

export interface IdleTTLDraft {
  enabled: boolean;
  value: number;
  unit: IdleTTLUnit;
}

const MINUTES_PER_HOUR = 60;
const MINUTES_PER_DAY = 1440;

export function idleTTLUnitRange(unit: IdleTTLUnit): { min: number; max: number } {
  switch (unit) {
    case 'days':
      return { min: 1, max: 30 };
    case 'hours':
      return { min: 1, max: 720 };
    default:
      return { min: MIN_OCTO_SESSION_IDLE_TTL_MINUTES, max: MAX_OCTO_SESSION_IDLE_TTL_MINUTES };
  }
}

export function minutesToIdleTTLDraft(rawMinutes: unknown): IdleTTLDraft {
  const mins = typeof rawMinutes === 'number' && Number.isFinite(rawMinutes) ? Math.trunc(rawMinutes) : 0;
  if (mins <= 0) {
    return {
      enabled: false,
      value: DEFAULT_ENABLED_OCTO_SESSION_IDLE_TTL_HOURS,
      unit: 'hours',
    };
  }
  if (mins % MINUTES_PER_DAY === 0) {
    return { enabled: true, value: mins / MINUTES_PER_DAY, unit: 'days' };
  }
  if (mins % MINUTES_PER_HOUR === 0) {
    return { enabled: true, value: mins / MINUTES_PER_HOUR, unit: 'hours' };
  }
  return { enabled: true, value: mins, unit: 'minutes' };
}

export function idleTTLDraftToMinutes(draft: IdleTTLDraft): number {
  if (!draft.enabled) {
    return 0;
  }
  const value = Number(draft.value);
  if (!Number.isFinite(value) || !Number.isInteger(value)) {
    return Number.NaN;
  }
  if (value === 0) {
    return 0;
  }
  const multiplier =
    draft.unit === 'days'
      ? MINUTES_PER_DAY
      : draft.unit === 'hours'
        ? MINUTES_PER_HOUR
        : 1;
  return value * multiplier;
}

export function isValidOctoSessionIdleTTLMinutes(minutes: number): boolean {
  if (!Number.isInteger(minutes)) {
    return false;
  }
  return (
    minutes === 0 ||
    (minutes >= MIN_OCTO_SESSION_IDLE_TTL_MINUTES && minutes <= MAX_OCTO_SESSION_IDLE_TTL_MINUTES)
  );
}

export function convertIdleTTLDraftUnit(draft: IdleTTLDraft, nextUnit: IdleTTLUnit): IdleTTLDraft {
  if (draft.unit === nextUnit) {
    return { ...draft };
  }
  const currentMinutes = idleTTLDraftToMinutes({ ...draft, enabled: true });
  const range = idleTTLUnitRange(nextUnit);
  if (!Number.isFinite(currentMinutes) || currentMinutes <= 0) {
    const fallback = nextUnit === 'days' ? 1 : nextUnit === 'hours' ? DEFAULT_ENABLED_OCTO_SESSION_IDLE_TTL_HOURS : 30;
    return { enabled: draft.enabled, value: fallback, unit: nextUnit };
  }
  const divisor =
    nextUnit === 'days'
      ? MINUTES_PER_DAY
      : nextUnit === 'hours'
        ? MINUTES_PER_HOUR
        : 1;
  const converted = Math.min(range.max, Math.max(range.min, Math.round(currentMinutes / divisor)));
  return { enabled: draft.enabled, value: converted, unit: nextUnit };
}
