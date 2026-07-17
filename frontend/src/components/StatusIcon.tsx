import { STATUS_CONFIG, type TaskStatus } from '../lib/status'

const CX = 7
const CY = 7
const OUTER_R = 6
const FILL_R = 3.5

function piePath(cx: number, cy: number, r: number, progress: number): string {
  const angle = 2 * Math.PI * progress
  const endX = cx + r * Math.sin(angle)
  const endY = cy - r * Math.cos(angle)
  const largeArc = progress > 0.5 ? 1 : 0
  return `M${cx},${cy} L${cx},${cy - r} A${r},${r} 0 ${largeArc},1 ${endX},${endY} Z`
}

function ProgressCircle({ progress, children }: { progress: number; children?: React.ReactNode }) {
  return (
    <>
      <circle cx={CX} cy={CY} r={OUTER_R} fill="none" stroke="currentColor" strokeWidth={1.5} />
      {progress === 1 ? (
        <circle cx={CX} cy={CY} r={OUTER_R} fill="currentColor" />
      ) : progress > 0 ? (
        <path d={piePath(CX, CY, FILL_R, progress)} fill="currentColor" />
      ) : null}
      {children}
    </>
  )
}

const RENDERERS: Record<TaskStatus, () => React.ReactNode> = {
  todo: () => <ProgressCircle progress={0} />,
  running: () => <ProgressCircle progress={0.5} />,
  review: () => <ProgressCircle progress={0.75} />,
  done: () => (
    <ProgressCircle progress={1}>
      <path
        d="M10.951 4.24896C11.283 4.58091 11.283 5.11909 10.951 5.45104L5.95104 10.451C5.61909 10.783 5.0809 10.783 4.74896 10.451L2.74896 8.45104C2.41701 8.11909 2.41701 7.5809 2.74896 7.24896C3.0809 6.91701 3.61909 6.91701 3.95104 7.24896L5.35 8.64792L9.74896 4.24896C10.0809 3.91701 10.6191 3.91701 10.951 4.24896Z"
        fill="white"
        stroke="none"
      />
    </ProgressCircle>
  ),
  failed: () => (
    <ProgressCircle progress={1}>
      <path
        d="M9.5 4.5L4.5 9.5 M4.5 4.5L9.5 9.5"
        stroke="white"
        strokeWidth={1.6}
        strokeLinecap="round"
        fill="none"
      />
    </ProgressCircle>
  ),
}

export function StatusIcon({
  status,
  className = 'h-4 w-4',
  inheritColor = false,
}: {
  status: TaskStatus
  className?: string
  inheritColor?: boolean
}) {
  const cfg = STATUS_CONFIG[status]
  const Renderer = RENDERERS[status]
  return (
    <svg
      viewBox="0 0 14 14"
      fill="none"
      className={`${className} ${inheritColor ? '' : cfg.iconColor} shrink-0`}
    >
      <Renderer />
    </svg>
  )
}
