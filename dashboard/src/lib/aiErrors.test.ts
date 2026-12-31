import { AI_ERROR_CODES, aiErrorText } from "./aiErrors";

// That every code of the AI service has a text is checked by intelligence-worker/tests/unit/test_error_texts.py.
describe("AI errors in plain words", () => {
  it("has a text for unknown codes too and uses no technical words", () => {
    for (const code of [...AI_ERROR_CODES, "internal", "new_code", null]) {
      const text = aiErrorText(code);
      expect(text).toMatch(/^The .*\.$/);
      expect(text).not.toMatch(/_|ollama|schema|token|model|server/i);
    }
  });
});
