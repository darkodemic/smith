/** The mark of the application: an anvil, drawn in the accent colour. */
export function Logo({ className }: { className?: string }) {
  return (
    <svg viewBox="0 0 24 24" className={className} aria-hidden fill="none">
      <rect width="24" height="24" rx="6" className="fill-accent" />
      <path
        d="M5.5 8.25h9.75c1.6 0 2.9.9 3.5 2.25h-5.1c-.5 1.5-1.4 2.55-2.65 3.1v1.15h2.25v2H8v-2h1.75v-1.2C8 12.9 6.4 11.1 5.5 8.25Z"
        className="fill-accent-foreground"
      />
    </svg>
  );
}
