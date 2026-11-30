import { CheckCircle2, Clock, Info, XCircle } from "lucide-react";
import type { StatusTone } from "@/lib/status-tone";
import { cn } from "@/lib/utils";

interface StatusBadgeProps {
  label: string;
  tone: StatusTone;
  className?: string;
}

const appearances = {
  success: { colors: "bg-success text-success-foreground border-transparent", Icon: CheckCircle2 },
  destructive: { colors: "bg-destructive text-destructive-foreground border-transparent", Icon: XCircle },
  warning: { colors: "bg-warning text-warning-foreground border-transparent", Icon: Clock },
  brand: { colors: "bg-brand-muted text-brand border-transparent", Icon: Info },
  neutral: { colors: "bg-muted text-muted-foreground border-border", Icon: Info },
};

export function StatusBadge({ label, tone, className }: StatusBadgeProps) {
  const { colors, Icon } = appearances[tone];
  return (
    <span className={cn(
      "inline-flex items-center gap-1.5 rounded-full border px-2.5 py-0.5 text-xs font-medium whitespace-nowrap",
      colors,
      className,
    )}>
      <Icon className="size-3.5 shrink-0" strokeWidth={2} aria-hidden="true" />
      <span>{label}</span>
    </span>
  );
}
