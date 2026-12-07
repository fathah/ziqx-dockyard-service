import { useEffect, useId, useRef, type ReactNode } from "react";
import { X } from "lucide-react";
import Button from "./Button";
import "./providers.css";

export default function Dialog({
  title,
  children,
  close,
  busy,
}: {
  title: string;
  children: ReactNode;
  close: () => void;
  busy?: boolean;
}) {
  const ref = useRef<HTMLDialogElement>(null);
  const heading = useId();
  useEffect(() => {
    const node = ref.current;
    node?.showModal();
    return () => node?.close();
  }, []);
  return (
    <dialog
      ref={ref}
      aria-labelledby={heading}
      className="provider-dialog"
      onCancel={(event) => {
        event.preventDefault();
        if (!busy) close();
      }}
    >
      <div className="provider-dialog-heading">
        <h2 id={heading}>{title}</h2>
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
