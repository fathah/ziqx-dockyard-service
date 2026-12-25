import { useLayoutEffect, useId, useRef, type ReactNode } from "react";
import { X } from "lucide-react";
import Button from "./Button";
import "./providers.css";

export default function Dialog({
  title,
  children,
  close,
  busy,
  subtitle,
  className,
}: {
  title: string;
  children: ReactNode;
  close: () => void;
  busy?: boolean;
  subtitle?: ReactNode;
  className?: string;
}) {
  const ref = useRef<HTMLDialogElement>(null);
  const heading = useId();
  // Close before React removes the dialog so the browser restores trigger focus.
  useLayoutEffect(() => {
    const node = ref.current;
    node?.showModal();
    return () => node?.close();
  }, []);
  return (
    <dialog
      ref={ref}
      aria-labelledby={heading}
      className={["provider-dialog", className].filter(Boolean).join(" ")}
      onCancel={(event) => {
        event.preventDefault();
        if (!busy) close();
      }}
    >
      <div className="provider-dialog-heading">
        <div>
          <h2 id={heading}>{title}</h2>
          {subtitle}
        </div>
        <Button
          type="button"
          className="icon-button"
          disabled={busy}
          onClick={close}
          aria-label="Close"
        >
          <X size={20} />
        </Button>
      </div>
      {children}
    </dialog>
  );
}
