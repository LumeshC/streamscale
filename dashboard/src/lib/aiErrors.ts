// P1-4: the AI service's error codes (intelligence-worker errors.py) in words for people who do not run the service.
// Each text says what happened and what to do next.
const TEXT: Record<string, string> = {
  provider_unavailable: "The AI is not reachable at the moment. Please try again later.",
  provider_timeout: "The AI took too long to answer. Please try again in a few minutes.",
  provider_rate_limited: "The AI is busy at the moment. Please try again in a few minutes.",
  provider_error: "The AI had a problem of its own. Please try again in a few minutes.",
  provider_rejected: "The AI could not work with this request. Trying again will probably not help.",
  model_not_found: "The AI is not set up completely. Please tell the administrator of this StreamScale.",
  invalid_model_output:
    "The AI wrote something that did not pass StreamScale's checks, so it is not shown. You can try again.",
  output_truncated: "The AI's answer got too long and was cut off, so it is not shown. You can try again.",
  usage_limit: "The AI has reached its limit for today. Please try again tomorrow.",
  invalid_schema: "The list of fields to extract cannot be used. Please check it and send it again.",
  embedding_dimension: "The AI is not set up correctly. Please tell the administrator of this StreamScale.",
  worker_lost: "The AI was interrupted. Please try again.",
};

export const AI_ERROR_CODES = Object.keys(TEXT);

export const aiErrorText = (code: string | null | undefined): string =>
  (code ? TEXT[code] : undefined) ?? "The AI ran into an unexpected problem. Please try again later.";
