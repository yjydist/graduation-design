import { useState, type FormEvent } from "react";
import { Loader2, Search } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { cn } from "@/lib/utils";

interface IdLookupFormProps {
  id: string;
  name: string;
  label: string;
  initialId?: string;
  pendingId?: string;
  placeholder: string;
  submitLabel: string;
  requiredMessage: string;
  onLookup: (id: string) => void;
  variant?: "default" | "secondary";
  className?: string;
}

/** Blocks resubmitting the pending ID while accepting a lookup for a different ID. */
export function IdLookupForm({
  id,
  name,
  label,
  initialId = "",
  pendingId,
  placeholder,
  submitLabel,
  requiredMessage,
  onLookup,
  variant = "default",
  className,
}: IdLookupFormProps) {
  const [input, setInput] = useState(initialId);
  const [invalid, setInvalid] = useState(false);
  const inputId = `${id}-input`;
  const errorId = `${id}-error`;
  const trimmedId = input.trim();
  const pending = pendingId !== undefined && trimmedId === pendingId;
  const SubmitIcon = pending ? Loader2 : Search;

  function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setInvalid(!trimmedId);
    if (trimmedId && !pending) onLookup(trimmedId);
  }

  return (
    <form onSubmit={handleSubmit} noValidate className={cn("space-y-1.5", className)}>
      <div className="flex flex-col gap-3 sm:flex-row sm:items-end">
        <div className="min-w-0 flex-1 space-y-1.5">
          <Label htmlFor={inputId} className="text-sm font-medium">
            {label}{" "}
            <span className="text-destructive" aria-hidden="true">*</span>
          </Label>
          <Input
            id={inputId}
            name={name}
            required
            aria-required="true"
            aria-invalid={invalid}
            aria-describedby={invalid ? errorId : undefined}
            value={input}
            onChange={(event) => {
              setInput(event.target.value);
              setInvalid(false);
            }}
            placeholder={placeholder}
            autoComplete="off"
            autoCapitalize="none"
            spellCheck={false}
            className={cn("h-9 rounded-lg font-mono text-xs", invalid && "border-destructive")}
          />
        </div>
        <Button type="submit" variant={variant} disabled={pending} className="h-9 shrink-0 gap-1.5 rounded-lg">
          <SubmitIcon className={cn("size-4", pending && "animate-spin")} strokeWidth={2} aria-hidden="true" />
          <span aria-live="polite">{pending ? "正在查询..." : submitLabel}</span>
        </Button>
      </div>
      {invalid && (
        <p id={errorId} role="alert" className="text-xs text-destructive">
          {requiredMessage}
        </p>
      )}
    </form>
  );
}
