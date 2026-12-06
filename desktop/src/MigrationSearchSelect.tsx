import { useEffect, useId, useRef, useState } from "react";
import { Check, ChevronDown, Search } from "lucide-react";

type Option = {
  value: string;
  label: string;
  detail?: string;
  keywords?: string;
};

export default function MigrationSearchSelect({
  label,
  placeholder,
  searchPlaceholder,
  options,
  value,
  disabled,
  onChange,
}: {
  label: string;
  placeholder: string;
  searchPlaceholder: string;
  options: Option[];
  value: string;
  disabled: boolean;
  onChange: (value: string) => void;
}) {
  const id = useId();
  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState("");
  const [active, setActive] = useState(0);
  const list = useRef<HTMLUListElement>(null);
  const selected = options.find((option) => option.value === value);
  const words = query.trim().toLowerCase().split(/\s+/);
  const matches = options.filter((option) => {
    const text = [option.label, option.detail, option.keywords]
      .join(" ")
      .toLowerCase();
    return words.every((word) => text.includes(word));
  });
  const expanded = open && !disabled;
  const index = Math.min(active, matches.length - 1);
  function start() {
    if (expanded || disabled) return;
    setQuery("");
    setActive(
      Math.max(
        0,
        options.findIndex((option) => option.value === value),
      ),
    );
    setOpen(true);
  }
  function choose(option: Option) {
    setOpen(false);
    if (option.value !== value) onChange(option.value);
  }
  useEffect(() => {
    if (expanded)
      list.current?.children[index]?.scrollIntoView({ block: "nearest" });
  }, [expanded, index]);
  return (
    <div className="migration-field migration-search">
      <label htmlFor={id}>{label}</label>
      <div className="migration-search-input">
        <input
          id={id}
          role="combobox"
          aria-autocomplete="list"
          autoComplete="off"
          aria-expanded={expanded}
          aria-controls={id + "-list"}
          aria-activedescendant={
            expanded && index >= 0 ? id + "-option-" + index : undefined
          }
          disabled={disabled}
          placeholder={expanded ? searchPlaceholder : placeholder}
          value={
            expanded
              ? query
              : [selected?.label, selected?.detail].filter(Boolean).join(" · ")
          }
          onFocus={start}
          onClick={start}
          onBlur={() => setOpen(false)}
          onChange={(e) => {
            setOpen(true);
            setQuery(e.currentTarget.value);
            setActive(0);
          }}
          onKeyDown={(e) => {
            if (e.nativeEvent.isComposing) return;
            if (e.key === "Escape") {
              if (expanded) e.preventDefault();
              setOpen(false);
              return;
            }
            if (e.key === "Enter") {
              e.preventDefault();
              if (!expanded) start();
              else if (matches[index]) choose(matches[index]);
              return;
            }
            if (e.key === "ArrowDown" || e.key === "ArrowUp") {
              e.preventDefault();
              if (!expanded) start();
              else
                setActive(
                  Math.max(
                    0,
                    Math.min(
                      matches.length - 1,
                      index + (e.key === "ArrowDown" ? 1 : -1),
                    ),
                  ),
                );
            }
          }}
        />
        {expanded ? (
          <Search size={15} aria-hidden="true" />
        ) : (
          <ChevronDown size={15} aria-hidden="true" />
        )}
      </div>
      <div className="migration-search-menu" hidden={!expanded}>
        <ul id={id + "-list"} role="listbox" aria-label={label} ref={list}>
          {expanded &&
            matches.map((option, i) => (
              <li
                key={option.value}
                id={id + "-option-" + i}
                role="option"
                aria-selected={option.value === value}
                data-active={i === index}
                onMouseDown={(e) => e.preventDefault()}
                onClick={() => choose(option)}
              >
                <span>
                  {option.label}
                  {option.detail && <small>{option.detail}</small>}
                </span>
                {option.value === value && (
                  <Check size={15} aria-hidden="true" />
                )}
              </li>
            ))}
        </ul>
        {expanded && !matches.length && (
          <p role="status">No matches. Try another search.</p>
        )}
      </div>
    </div>
  );
}
