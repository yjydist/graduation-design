import { useState, type FormEvent } from "react";
import { Search } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { cn } from "@/lib/utils";

interface IdLookupFormProps {
  id: string;
  name: string;
  label: string;
  initialId?: string;
  placeholder: string;
  submitLabel: string;
  requiredMessage: string;
  onLookup: (id: string) => void;
  variant?: "default" | "secondary";
  className?: string;
}

/** Keeps the current input until its parent selects a different lookup ID. */
export function IdLookupForm({
  id,
  name,
  label,
  initialId = "",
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

  function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const trimmedId = input.trim();
    setInvalid(!trimmedId);
    if (trimmedId) onLookup(trimmedId);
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
        <Button type="submit" variant={variant} className="h-9 shrink-0 gap-1.5 rounded-lg">
          <Search className="size-4" strokeWidth={2} aria-hidden="true" />
          <span>{submitLabel}</span>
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
