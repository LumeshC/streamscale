import { useEffect, useRef } from "react";

/** Inline confirmation (role=alertdialog) for destructive actions; focuses Cancel first. */
export function Confirm({
  title,
  body,
  confirmLabel,
  busy,
  onConfirm,
  onCancel,
}: {
  title: string;
  body: string;
  confirmLabel: string;
  busy?: boolean;
  onConfirm: () => void;
  onCancel: () => void;
}) {
  const cancelRef = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    const before = document.activeElement;
    cancelRef.current?.focus();
    // Closed: back to the button that asked, if it is still there.
    return () => {
      if (before instanceof HTMLElement && before.isConnected) before.focus();
    };
  }, []);
  return (
    <div
      className="confirm"
      role="alertdialog"
      aria-labelledby="confirm-title"
      aria-describedby="confirm-body"
      onKeyDown={(e) => {
        if (e.key === "Escape") onCancel();
      }}
    >
      <strong id="confirm-title">{title}</strong>
      <p id="confirm-body">{body}</p>
      <div className="row">
        <button ref={cancelRef} className="btn" onClick={onCancel} disabled={busy}>
          Cancel
        </button>
        <button className="btn btn-danger" onClick={onConfirm} disabled={busy}>
          {busy ? "Working…" : confirmLabel}
        </button>
      </div>
    </div>
  );
}
