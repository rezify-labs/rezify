// Placeholders shaped like the content they stand for; every loading card or list uses them.
export function Skeleton({ className = "" }: { className?: string }) {
  return <div aria-hidden="true" className={`animate-shimmer rounded-md bg-[linear-gradient(90deg,rgb(15_90_75/0.08)_0%,rgb(45_180_150/0.18)_50%,rgb(15_90_75/0.08)_100%)] bg-[length:200%_100%] ${className}`} />;
}

export function CardSkeleton() {
  return (
    <div className="flex flex-col gap-4 rounded-xl border border-pine/[0.12] bg-gradient-to-br from-white/90 via-[#f3faf7]/90 to-[#e6f4ee]/90 p-5 shadow-[0_1px_2px_rgb(8_46_39/0.04),0_8px_24px_-12px_rgb(8_46_39/0.12)]" aria-busy="true">
      <div className="flex items-start gap-4">
        <Skeleton className="h-12 w-12 rounded-xl" />
        <div className="flex-1 space-y-2">
          <Skeleton className="h-4 w-2/3" />
          <Skeleton className="h-3 w-1/3" />
        </div>
      </div>
      <Skeleton className="h-3 w-full" />
      <Skeleton className="h-3 w-4/5" />
      <div className="flex gap-2 border-t border-pine/10 pt-4">
        <Skeleton className="h-9 w-28 rounded-lg" />
        <Skeleton className="h-9 w-20 rounded-lg" />
      </div>
    </div>
  );
}

export function RowSkeleton() {
  return (
    <div className="flex items-center gap-4 border-b border-pine/10 px-5 py-4 last:border-0" aria-busy="true">
      <div className="flex-1 space-y-2">
        <Skeleton className="h-4 w-1/3" />
        <Skeleton className="h-3 w-1/2" />
      </div>
      <Skeleton className="h-8 w-20 rounded-lg" />
    </div>
  );
}

export function PageSkeleton() {
  return (
    <div className="flex h-screen">
      <div className="w-60 shrink-0 bg-ink" />
      <div className="flex-1 space-y-6 p-8">
        <Skeleton className="h-8 w-48" />
        <Skeleton className="h-4 w-96 max-w-full" />
        <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
          <CardSkeleton />
          <CardSkeleton />
        </div>
      </div>
    </div>
  );
}
