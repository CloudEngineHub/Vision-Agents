// What went wrong in a reply's A2UI, as the app is told. Free of the A2UI core, so a renderer
// that loads the core later can report before it has.
/** What went wrong in a reply's A2UI, as the A2UI specification reports it to an agent. */
export type A2UIError = {
  /** A code such as `VALIDATION_FAILED` or `EXPRESSION_ERROR`. */
  code: string;
  message: string;
  /** Where in the message it went wrong, as a JSON pointer. */
  path?: string | undefined;
  surfaceId?: string | undefined;
};

/** An error as the A2UI core reports it, any of whose fields may be missing or of another type. */
export type RendererError = {
  code?: unknown;
  message?: unknown;
  path?: unknown;
  surfaceId?: unknown;
};

/** An error of the A2UI core as an `A2UIError`. */
export const errorOf = (error: RendererError): A2UIError => ({
  code: typeof error.code === "string" ? error.code : "EXECUTION_ERROR",
  message: typeof error.message === "string" ? error.message : String(error.message),
  ...(typeof error.path === "string" ? { path: error.path } : {}),
  ...(typeof error.surfaceId === "string" ? { surfaceId: error.surfaceId } : {}),
});

/** Tells the app what went wrong in a reply's A2UI with its `onError`, else logs it. */
export const reportA2UIError = (
  onError: ((error: A2UIError, messageId?: string) => void) | undefined,
  error: A2UIError,
  messageId?: string,
) => {
  if (onError) onError(error, messageId);
  else console.error(`A reply's A2UI can't show: ${error.code} ${error.message}`, error);
};
