// Hermes on iOS formats units with Foundation, which ignores the narrow width ("1 sec"), so there
// the units are written the way they are without Intl.
const honoursNarrowUnits = (() => {
  try {
    return new Intl.NumberFormat("en", { style: "unit", unit: "second", unitDisplay: "narrow" }).format(1) === "1s";
  } catch {
    return false;
  }
})();

// One formatter per locale and unit: making one costs far more than formatting, and every step of
// every reply formats its duration each time it renders.
const formatters = new Map<string, Intl.NumberFormat | null>();

function formatterFor(locale: string, name: "minute" | "second"): Intl.NumberFormat | null {
  const key = `${locale}:${name}`;
  let formatter = formatters.get(key);
  if (formatter === undefined) {
    try {
      formatter = new Intl.NumberFormat(locale, { style: "unit", unit: name, unitDisplay: "narrow" });
    } catch {
      formatter = null;
    }
    formatters.set(key, formatter);
  }
  return formatter;
}

function unit(locale: string, value: number, name: "minute" | "second"): string {
  const formatter = honoursNarrowUnits ? formatterFor(locale, name) : null;
  return formatter ? formatter.format(value) : `${value}${name === "minute" ? "m" : "s"}`;
}

/**
 * A whole number of seconds as minutes and seconds, in narrow units: "7s", "1m 5s". The units are
 * in `locale`'s language, English when it is left out.
 */
export function formatMinutesAndSeconds(totalSeconds: number, locale: string | undefined = "en"): string {
  const seconds = Math.max(0, Math.floor(totalSeconds));
  const minutes = Math.floor(seconds / 60);
  const rest = seconds % 60;
  if (minutes === 0) {
    return unit(locale, rest, "second");
  }
  if (rest === 0) {
    return unit(locale, minutes, "minute");
  }
  return `${unit(locale, minutes, "minute")} ${unit(locale, rest, "second")}`;
}

/**
 * A tool call's duration: tenths below a second ("0.4s"), then minutes and seconds, in `locale`'s
 * language, English when it is left out.
 */
export function formatCallDuration(durationSeconds: number, locale: string | undefined = "en"): string {
  return durationSeconds < 1
    ? unit(locale, Math.round(durationSeconds * 10) / 10, "second")
    : formatMinutesAndSeconds(Math.round(durationSeconds), locale);
}
