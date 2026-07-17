"use client"

import * as ResizablePrimitive from "react-resizable-panels"

import { cn } from "@/lib/utils"

function ResizablePanelGroup({
  className,
  ...props
}: ResizablePrimitive.GroupProps) {
  return (
    <ResizablePrimitive.Group
      data-slot="resizable-panel-group"
      className={cn(
        "flex h-full w-full aria-[orientation=vertical]:flex-col",
        className
      )}
      {...props}
    />
  )
}

function ResizablePanel({ ...props }: ResizablePrimitive.PanelProps) {
  return <ResizablePrimitive.Panel data-slot="resizable-panel" {...props} />
}

function ResizableHandle({
  withHandle,
  className,
  ...props
}: ResizablePrimitive.SeparatorProps & {
  withHandle?: boolean
}) {
  return (
    <ResizablePrimitive.Separator
      data-slot="resizable-handle"
      className={cn(
        // Real-width divider so pointer events have something to land
        // on — the shadcn-default w-0 + absolute pseudo-elements
        // approach silently breaks dragging when the library wires
        // its handlers to the div's bounding box. 6px is wide enough
        // to grab easily, narrow enough to look like a divider.
        "group/handle relative z-20 flex w-1.5 shrink-0 cursor-col-resize items-center justify-center bg-border transition-colors hover:bg-foreground/30 data-[separator=active]:bg-brand focus-visible:outline-hidden aria-[orientation=horizontal]:h-1.5 aria-[orientation=horizontal]:w-full aria-[orientation=horizontal]:cursor-row-resize",
        className
      )}
      {...props}
    >
      {withHandle && (
        <div className="pointer-events-none z-10 flex h-10 w-0.5 shrink-0 rounded-full bg-muted-foreground/40 transition-colors group-hover/handle:bg-muted-foreground/70 aria-[orientation=horizontal]:h-0.5 aria-[orientation=horizontal]:w-10" />
      )}
    </ResizablePrimitive.Separator>
  )
}

export { ResizableHandle, ResizablePanel, ResizablePanelGroup }
