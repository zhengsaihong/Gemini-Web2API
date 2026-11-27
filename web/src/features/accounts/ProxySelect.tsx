import { Select } from '@/components/ui/select'
import { useProxies } from '@/features/settings/queries'

// ProxySelect 选择代理池中的现有代理，也支持代理池自动选择与直连
export function ProxySelect({
  id,
  label,
  value,
  onValueChange,
}: {
  id: string
  label: string
  value: string
  onValueChange: (value: string) => void
}) {
  const proxies = useProxies()
  const options = [
    { value: '', label: '代理池（自动选择）' },
    { value: 'direct', label: '直连' },
    ...(proxies.data ?? []).map((proxy) => ({ value: proxy.url, label: proxy.url })),
  ]
  const selected = options.some((option) => option.value === value) ? value : ''
  return (
    <Select
      id={id}
      label={label}
      value={selected}
      onValueChange={onValueChange}
      options={options}
      className="w-full"
    />
  )
}
