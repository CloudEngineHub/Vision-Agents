let device: string | undefined;

/** The device's locale, as the person reads numbers and durations elsewhere. */
export const deviceLocale = () => {
  if (device === undefined) {
    try {
      device = Intl.DateTimeFormat().resolvedOptions().locale || "en-US";
    } catch {
      device = "en-US";
    }
  }
  return device;
};
