import { useEffect, useRef, useState, type ReactNode } from "react";
import { Check, Copy } from "lucide-react";
import { notify } from "@/lib/notify";
import { Button } from "@/components/ui/button";
import { EMPTY_PLACEHOLDER } from "@/lib/format";
import { cn } from "@/lib/utils";

export interface KeyValueItem {
  label: string;
  value: ReactNode;
  mono?: boolean;
  copyText?: string;
}

export interface KeyValueListProps {
  items: KeyValueItem[];
  columns?: 1 | 2 | 3;
  omitEmpty?: boolean;
  className?: string;
}

function CopyButton({ text, label }: { text: string; label: string }) {
  const [copied, setCopied] = useState(false);

  const resetTimer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const copyRequest = useRef<AbortController | null>(null);

  useEffect(() => () => {
    copyRequest.current?.abort();
    clearTimeout(resetTimer.current);
  }, []);

  const handleCopy = async () => {
    copyRequest.current?.abort();
    const currentCopy = new AbortController();
    copyRequest.current = currentCopy;
    try {
      await navigator.clipboard.writeText(text);
      if (currentCopy.signal.aborted) return;
      setCopied(true);
      notify.success(`已复制${label}.`);
      clearTimeout(resetTimer.current);
      resetTimer.current = setTimeout(() => setCopied(false), 1800);
    } catch {
      if (!currentCopy.signal.aborted) {
        notify.error("复制失败. 请手动选中并复制.");
      }
    }
  };

  return (
    <Button
      type="button"
      variant="ghost"
      size="icon"
      onClick={() => void handleCopy()}
      aria-label={`复制${label}`}
      className="size-9 shrink-0 rounded-md text-muted-foreground hover:text-foreground"
    >
      {copied ? (
        <Check className="size-3.5 text-success" strokeWidth={2} aria-hidden="true" />
      ) : (
        <Copy className="size-3.5" strokeWidth={2} aria-hidden="true" />
      )}
    </Button>
  );
}

export function KeyValueList({
  items,
  columns = 2,
  omitEmpty = false,
  className,
}: KeyValueListProps) {
  const gridClass = {
    1: "grid-cols-1",
    2: "grid-cols-1 sm:grid-cols-2",
    3: "grid-cols-1 sm:grid-cols-2 lg:grid-cols-3",
  }[columns];

  return (
    <dl className={cn("grid gap-4", gridClass, className)}>
      {items.map((item) => {
        const isEmpty =
          item.value === null ||
          item.value === undefined ||
          item.value === "";
        if (isEmpty && omitEmpty) return null;
        return (
          <div key={item.label} className="min-w-0 space-y-1">
            <dt className="text-xs font-medium text-muted-foreground">
              {item.label}
            </dt>
            <dd className="flex items-start justify-between gap-2 text-sm leading-6 text-foreground">
              <span
                className={cn(
                  "min-w-0 flex-1 break-all",
                  item.mono && "font-mono text-xs leading-5",
                  isEmpty && "text-muted-foreground",
                )}
              >
                {isEmpty ? EMPTY_PLACEHOLDER : item.value}
              </span>
              {!isEmpty && item.copyText && (
                <CopyButton text={item.copyText} label={item.label} />
              )}
            </dd>
          </div>
        );
      })}
    </dl>
  );
}
