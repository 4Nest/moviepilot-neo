import React from 'react'
import {
  flexRender,
  getCoreRowModel,
  getSortedRowModel,
  useReactTable,
  type ColumnDef,
  type SortingState,
} from '@tanstack/react-table'
import { ArrowDown, ArrowUp, ArrowUpDown } from 'lucide-react'
import { cn } from '../cn'
import { EmptyState, Skeleton } from './Primitives'

export interface DataTableProps<TData> {
  data: TData[]
  columns: ColumnDef<TData, any>[]
  loading?: boolean
  emptyTitle?: string
  emptyDescription?: string
  onRowClick?: (row: TData) => void
  className?: string
  compact?: boolean
}

export function DataTable<TData>({
  data,
  columns,
  loading = false,
  emptyTitle = '暂无记录',
  emptyDescription,
  onRowClick,
  className,
  compact = false,
}: DataTableProps<TData>) {
  const [sorting, setSorting] = React.useState<SortingState>([])

  const table = useReactTable({
    data,
    columns,
    state: { sorting },
    onSortingChange: setSorting,
    getCoreRowModel: getCoreRowModel(),
    getSortedRowModel: getSortedRowModel(),
  })

  if (loading) {
    return (
      <div
        className={cn(
          'rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] [box-shadow:var(--card-shadow)] p-4 space-y-2.5',
          className,
        )}
      >
        {Array.from({ length: 5 }).map((_, idx) => (
          <Skeleton key={idx} className="h-9 w-full" />
        ))}
      </div>
    )
  }

  if (data.length === 0) {
    return (
      <div
        className={cn(
          'rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] [box-shadow:var(--card-shadow)]',
          className,
        )}
      >
        <EmptyState title={emptyTitle} description={emptyDescription} />
      </div>
    )
  }

  return (
    <div
      className={cn(
        'rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] [box-shadow:var(--card-shadow)] overflow-x-auto',
        className,
      )}
    >
      <table className="w-full border-collapse text-left">
        <thead>
          {table.getHeaderGroups().map(headerGroup => (
            <tr key={headerGroup.id} className="border-b border-[var(--border-subtle)] bg-[var(--surface-recessed)]">
              {headerGroup.headers.map(header => {
                const canSort = header.column.getCanSort()
                const sorted = header.column.getIsSorted()
                return (
                  <th
                    key={header.id}
                    onClick={canSort ? header.column.getToggleSortingHandler() : undefined}
                    className={cn(
                      'text-[11px] font-medium text-[var(--fg-muted)] whitespace-nowrap select-none',
                      compact ? 'px-3 py-2.5' : 'px-4 py-3',
                      canSort && 'cursor-pointer hover:text-[var(--fg-primary)] transition-colors',
                    )}
                  >
                    <div className="inline-flex items-center gap-1">
                      {header.isPlaceholder ? null : flexRender(header.column.columnDef.header, header.getContext())}
                      {canSort &&
                        (sorted === 'asc' ? (
                          <ArrowUp className="h-3 w-3 text-[var(--accent-text)]" />
                        ) : sorted === 'desc' ? (
                          <ArrowDown className="h-3 w-3 text-[var(--accent-text)]" />
                        ) : (
                          <ArrowUpDown className="h-3 w-3 opacity-45" />
                        ))}
                    </div>
                  </th>
                )
              })}
            </tr>
          ))}
        </thead>
        <tbody className="divide-y divide-[var(--border-subtle)]">
          {table.getRowModel().rows.map(row => (
            <tr
              key={row.id}
              tabIndex={onRowClick ? 0 : undefined}
              onClick={onRowClick ? () => onRowClick(row.original) : undefined}
              onKeyDown={
                onRowClick
                  ? e => {
                      if (e.key !== 'Enter' && e.key !== ' ') return
                      // 忽略源自单元格内按钮、链接、输入框等可交互子元素的冒泡事件
                      if (
                        e.target !== e.currentTarget &&
                        e.target instanceof HTMLElement &&
                        e.target.closest(
                          'button, a, input, select, textarea, [role="button"], [role="checkbox"], [role="switch"], [contenteditable="true"]',
                        )
                      ) {
                        return
                      }
                      e.preventDefault()
                      onRowClick(row.original)
                    }
                  : undefined
              }
              className={cn(
                'transition-colors duration-150 hover:bg-[var(--tile-bg)]',
                onRowClick &&
                  'cursor-pointer focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-[var(--accent-primary)] focus-visible:bg-[var(--tile-bg)]',
              )}
            >
              {row.getVisibleCells().map(cell => (
                <td
                  key={cell.id}
                  className={cn(
                    'text-[13px] text-[var(--fg-primary)] align-middle',
                    compact ? 'px-3 py-2.5' : 'px-4 py-3',
                  )}
                >
                  {flexRender(cell.column.columnDef.cell, cell.getContext())}
                </td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}
