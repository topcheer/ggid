/**
 * Helper to extract a human-friendly error message from a fetch Response or Error.
 * Handles both structured ({error:{code, message}}) and flat ({error: "msg"}) formats.
 */
export async function extractErrorMessage(resp: Response | null, fallback: string): Promise<string> {
  if (!resp) return fallback;
  try {
    const data = await resp.json();
    if (typeof data.error === "string") return data.error_description || data.error;
    if (data.error?.message) return data.error.message;
    if (data.error?.code) return data.error.code;
    if (data.message) return data.message;
    if (data.detail) return data.detail;
    return fallback;
  } catch {
    return fallback;
  }
}

/**
 * Get error message from a caught exception, preferring .message but falling back to fallback.
 */
export function getErrorMessage(err: unknown, fallback: string): string {
  if (typeof err === "string") return err || fallback;
  if (err instanceof Error) {
    // If it's an ApiError from parseApiError, use the detail
    const apiErr = err as any;
    if (apiErr.detail && apiErr.detail !== "Request Failed") return apiErr.detail;
    if (apiErr.title && apiErr.title !== "Request Failed") return apiErr.title;
    return err.message || fallback;
  }
  return fallback;
}