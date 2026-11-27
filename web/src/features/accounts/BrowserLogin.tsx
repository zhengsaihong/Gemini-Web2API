import { useQueryClient } from '@tanstack/react-query'
import { type KeyboardEvent, type PointerEvent, useEffect, useRef, useState } from 'react'

import { Button } from '@/components/ui/button'
import { Callout } from '@/components/ui/callout'
import { Dialog, DialogContent, DialogTrigger } from '@/components/ui/dialog'
import { Field } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Section } from '@/components/ui/page'
import { toast } from '@/components/ui/toast'
import { importMessages, taskMessages } from '@/features/accounts/messages'
import { ProxySelect } from '@/features/accounts/ProxySelect'
import { accountsKey } from '@/features/accounts/queries'
import { appURL } from '@/lib/api'
import { useMessages } from '@/lib/i18n'

interface Frame {
  context: string
  host: string | null
  height: number
  width: number
}

interface PageDialog {
  kind: string
  message: string
  value: string
}

type Message =
  | { type: 'status'; status: 'starting' | 'waiting' | 'saving'; message: string }
  | { type: 'frame'; context: string; url: string; width: number; height: number }
  | { type: 'dialog'; dialog: PageDialog | null }
  | { type: 'error'; message: string }
  | { type: 'done' }

// BrowserLogin opens an isolated browser in the account import page.
export function BrowserLogin() {
  const m = useMessages(importMessages)
  const task = useMessages(taskMessages)
  const [open, setOpen] = useState(false)
  const [proxy, setProxy] = useState('')
  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <Section
        title="浏览器登录"
        description="在内嵌窗口登录 Google 并导入 Gemini 账号。"
        actions={
          <DialogTrigger asChild>
            <Button variant="primary">打开内置浏览器</Button>
          </DialogTrigger>
        }
      >
        <div className="w-full max-w-[32rem]">
          <Field id="browser-login-proxy" label={m.proxy} description={m.proxyHint}>
            <ProxySelect
              id="browser-login-proxy"
              label={m.proxy}
              value={proxy}
              onValueChange={setProxy}
            />
          </Field>
        </div>
      </Section>
      {open && (
        <DialogContent title="浏览器登录" closeLabel={task.close} viewport>
          <LoginViewer
            proxy={proxy}
            onDone={() => {
              setOpen(false)
            }}
          />
        </DialogContent>
      )}
    </Dialog>
  )
}

function LoginViewer({ proxy, onDone }: { proxy: string; onDone: () => void }) {
  const client = useQueryClient()
  const finish = useRef(onDone)
  const [status, setStatus] = useState<'starting' | 'waiting' | 'saving' | 'closed'>('starting')
  const [error, setError] = useState('')
  const [frame, setFrame] = useState<Frame | null>(null)
  const [pageDialog, setPageDialog] = useState<PageDialog | null>(null)
  const [dialogText, setDialogText] = useState('')
  const canvas = useRef<HTMLCanvasElement>(null)
  const sink = useRef<HTMLTextAreaElement>(null)
  const socket = useRef<WebSocket>(null)
  const displayed = useRef<Frame>(null)
  const pressed = useRef(new Map<string, string>())

  useEffect(() => {
    const address = new URL(appURL('/api/accounts/import/browser-login'), window.location.href)
    address.protocol = address.protocol === 'https:' ? 'wss:' : 'ws:'
    let connection: WebSocket | undefined
    let active = true
    let ended = false
    let meta: Frame | null = null
    let sequence = 0

    const timer = window.setTimeout(() => {
      const currentSocket = new WebSocket(address)
      currentSocket.binaryType = 'blob'
      socket.current = currentSocket
      connection = currentSocket
      currentSocket.onopen = () => {
        currentSocket.send(JSON.stringify({ proxy }))
      }
      currentSocket.onmessage = (event: MessageEvent<string | Blob>) => {
        if (typeof event.data !== 'string') {
          const current = meta
          const drawing = ++sequence
          if (!current) return
          void createImageBitmap(event.data)
            .then((bitmap) => {
              const target = canvas.current
              if (active && target && drawing === sequence) {
                if (target.width !== bitmap.width) target.width = bitmap.width
                if (target.height !== bitmap.height) target.height = bitmap.height
                target.getContext('2d')?.drawImage(bitmap, 0, 0)
                if (!displayed.current) sink.current?.focus({ preventScroll: true })
                displayed.current = current
                setFrame(current)
              }
              bitmap.close()
            })
            .catch(() => undefined)
          return
        }
        const message = JSON.parse(event.data) as Message
        switch (message.type) {
          case 'frame':
            meta = {
              context: message.context,
              host: new URL(message.url, address).hostname || null,
              height: message.height,
              width: message.width,
            }
            break
          case 'status':
            setStatus(message.status)
            setError(message.message)
            break
          case 'dialog':
            setPageDialog(message.dialog)
            setDialogText(message.dialog?.value ?? '')
            break
          case 'error':
            ended = true
            setStatus('closed')
            setError(message.message)
            break
          case 'done':
            ended = true
            void client.invalidateQueries({ queryKey: accountsKey })
            toast({ tone: 'success', title: 'Gemini 账号已导入' })
            finish.current()
            break
        }
      }
      currentSocket.onclose = () => {
        if (!active || ended) return
        setStatus('closed')
        setError('登录窗口已断开。请关闭后重新打开。')
      }
    }, 0)
    return () => {
      active = false
      socket.current = null
      window.clearTimeout(timer)
      connection?.close()
    }
  }, [client, proxy])

  function send(message: Record<string, unknown>) {
    if (socket.current?.readyState === WebSocket.OPEN) {
      socket.current.send(JSON.stringify(message))
    }
  }

  function sendInput(message: Record<string, unknown>) {
    if (displayed.current) send({ ...message, context: displayed.current.context })
  }

  function point(event: { clientX: number; clientY: number }) {
    const bounds = canvas.current?.getBoundingClientRect()
    const current = displayed.current
    if (!bounds || !current) return { x: 0, y: 0 }
    return {
      x: ((event.clientX - bounds.left) * current.width) / bounds.width,
      y: ((event.clientY - bounds.top) * current.height) / bounds.height,
    }
  }

  function pointer(event: PointerEvent<HTMLCanvasElement>, action: 'down' | 'move' | 'up') {
    if (action === 'down') {
      event.preventDefault()
      sink.current?.focus({ preventScroll: true })
      event.currentTarget.setPointerCapture(event.pointerId)
    }
    if (action === 'move' && (socket.current?.bufferedAmount ?? 0) > 1024) return
    sendInput({ type: 'pointer', action, button: event.button, ...point(event) })
  }

  function releaseKeys(pasting = false) {
    for (const [code, key] of pressed.current) {
      if (pasting && key !== 'Control' && key !== 'Meta') continue
      pressed.current.delete(code)
      sendInput({ type: 'key', action: 'up', key })
    }
  }

  function keyDown(event: KeyboardEvent<HTMLTextAreaElement>) {
    if (
      event.nativeEvent.isComposing ||
      ['Process', 'Unidentified', 'Dead', 'AltGraph'].includes(event.key)
    )
      return
    event.stopPropagation()
    if ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === 'v') return
    event.preventDefault()
    pressed.current.set(event.code || event.key, event.key)
    sendInput({ type: 'key', action: 'down', key: event.key })
  }

  function keyUp(event: KeyboardEvent<HTMLTextAreaElement>) {
    const code = event.code || event.key
    const key = pressed.current.get(code)
    if (!key) return
    event.preventDefault()
    pressed.current.delete(code)
    sendInput({ type: 'key', action: 'up', key })
  }

  useEffect(() => {
    const target = canvas.current
    if (!target) return
    const wheel = (event: WheelEvent) => {
      event.preventDefault()
      const current = displayed.current
      if (!current || socket.current?.readyState !== WebSocket.OPEN) return
      const bounds = target.getBoundingClientRect()
      const unit = event.deltaMode === 1 ? 16 : event.deltaMode === 2 ? current.height : 1
      socket.current.send(
        JSON.stringify({
          type: 'wheel',
          context: current.context,
          x: ((event.clientX - bounds.left) * current.width) / bounds.width,
          y: ((event.clientY - bounds.top) * current.height) / bounds.height,
          dx: event.deltaX * unit,
          dy: event.deltaY * unit,
        }),
      )
    }
    target.addEventListener('wheel', wheel, { passive: false })
    return () => {
      target.removeEventListener('wheel', wheel)
    }
  }, [])

  function answer(accept: boolean) {
    send({ type: 'dialog', accept, text: dialogText })
    setPageDialog(null)
    requestAnimationFrame(() => sink.current?.focus({ preventScroll: true }))
  }

  return (
    <div className="flex min-h-0 flex-1 flex-col gap-3">
      <p role="status" className="text-sm text-foreground-muted">
        {status === 'starting' && '正在启动浏览器，首次使用时会准备 Camoufox。'}
        {status === 'waiting' && (frame?.host ?? '正在加载 Gemini')}
        {status === 'saving' && '正在验证并导入账号…'}
      </p>
      {error && (
        <Callout tone="error" role="alert">
          {error}
        </Callout>
      )}
      {pageDialog && status !== 'closed' && (
        <div className="flex flex-col gap-3">
          <p>{pageDialog.message}</p>
          {pageDialog.kind === 'prompt' && (
            <Input
              aria-label="输入"
              value={dialogText}
              onChange={(event) => {
                setDialogText(event.target.value)
              }}
            />
          )}
          <div className="flex justify-end gap-2">
            {pageDialog.kind !== 'alert' && (
              <Button
                variant="secondary"
                onClick={() => {
                  answer(false)
                }}
              >
                取消
              </Button>
            )}
            <Button
              onClick={() => {
                answer(true)
              }}
            >
              确定
            </Button>
          </div>
        </div>
      )}
      <div
        className={
          pageDialog
            ? 'hidden'
            : '[container-type:size] relative grid min-h-0 flex-1 place-items-center overflow-hidden'
        }
      >
        <canvas
          ref={canvas}
          aria-label="登录浏览器画面"
          className={frame ? 'block touch-none' : 'invisible'}
          style={
            frame
              ? {
                  aspectRatio: `${String(frame.width)} / ${String(frame.height)}`,
                  width: `min(100cqw, calc(100cqh * ${String(frame.width / frame.height)}))`,
                }
              : undefined
          }
          onPointerDown={(event) => {
            pointer(event, 'down')
          }}
          onPointerMove={(event) => {
            pointer(event, 'move')
          }}
          onPointerUp={(event) => {
            pointer(event, 'up')
          }}
          onPointerCancel={(event) => {
            pointer(event, 'up')
          }}
          onContextMenu={(event) => {
            event.preventDefault()
          }}
        />
        <textarea
          ref={sink}
          className="absolute top-0 left-0 size-px resize-none opacity-0"
          aria-label="浏览器键盘输入"
          autoComplete="off"
          autoCapitalize="off"
          spellCheck={false}
          onKeyDown={keyDown}
          onKeyUp={keyUp}
          onBlur={() => {
            releaseKeys()
          }}
          onPaste={(event) => {
            event.preventDefault()
            releaseKeys(true)
            sendInput({
              type: 'text',
              text: event.clipboardData.getData('text/plain').slice(0, 1024),
            })
          }}
          onCompositionEnd={(event) => {
            sendInput({ type: 'text', text: event.data })
            event.currentTarget.value = ''
          }}
        />
      </div>
      <Button
        className="shrink-0 self-end"
        disabled={!frame || Boolean(pageDialog) || status !== 'waiting'}
        onClick={() => {
          send({ type: 'confirm' })
        }}
      >
        完成登录并导入
      </Button>
    </div>
  )
}
