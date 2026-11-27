import { useQueryClient } from '@tanstack/react-query'
import { LockKeyhole } from 'lucide-react'
import { type KeyboardEvent, type PointerEvent, useEffect, useRef, useState } from 'react'

import { Button } from '@/components/ui/button'
import { Callout } from '@/components/ui/callout'
import { Field } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Section } from '@/components/ui/page'
import { toast } from '@/components/ui/toast'
import { importMessages } from '@/features/accounts/messages'
import { ProxySelect } from '@/features/accounts/ProxySelect'
import { accountsKey } from '@/features/accounts/queries'
import { appURL } from '@/lib/api'
import { useMessages } from '@/lib/i18n'

interface Frame {
  context: string
  host: string | null
  secure: boolean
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
  const [loginProxy, setLoginProxy] = useState<string | null>(null)
  const [visible, setVisible] = useState(false)
  const [proxy, setProxy] = useState('')
  return (
    <>
      <Section
        title="浏览器登录"
        description="在内置浏览器完成 Google 登录，返回 Gemini 后自动导入账号。"
        actions={
          <Button
            variant="primary"
            onClick={() => {
              setLoginProxy(loginProxy ?? proxy)
              setVisible(true)
            }}
          >
            {loginProxy === null ? '打开内置浏览器' : '继续登录'}
          </Button>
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
      {loginProxy !== null && (
        <LoginViewer
          proxy={loginProxy}
          visible={visible}
          onHide={() => {
            setVisible(false)
          }}
          onClose={() => {
            setLoginProxy(null)
            setVisible(false)
          }}
        />
      )}
    </>
  )
}

export function LoginViewer({
  proxy,
  accountID,
  visible,
  onHide,
  onClose,
}: {
  proxy?: string
  accountID?: string
  visible: boolean
  onHide: () => void
  onClose: () => void
}) {
  const client = useQueryClient()
  const finish = useRef(onClose)
  const [status, setStatus] = useState<'starting' | 'waiting' | 'saving' | 'closed'>('starting')
  const [error, setError] = useState('')
  const [frame, setFrame] = useState<Frame | null>(null)
  const [pageDialog, setPageDialog] = useState<PageDialog | null>(null)
  const [dialogText, setDialogText] = useState('')
  const windowDialog = useRef<HTMLDialogElement>(null)
  const canvas = useRef<HTMLCanvasElement>(null)
  const sink = useRef<HTMLTextAreaElement>(null)
  const socket = useRef<WebSocket>(null)
  const displayed = useRef<Frame>(null)
  const pressed = useRef(new Map<string, string>())

  useEffect(() => {
    const element = windowDialog.current
    if (!element) return
    if (visible && !element.open) {
      element.showModal()
      if (displayed.current) sink.current?.focus({ preventScroll: true })
    } else if (!visible && element.open) {
      element.close()
    }
  }, [visible])

  useEffect(() => {
    const path = accountID
      ? `/api/accounts/${encodeURIComponent(accountID)}/browser-login`
      : '/api/accounts/import/browser-login'
    const address = new URL(appURL(path), window.location.href)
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
          case 'frame': {
            const page = new URL(message.url, address)
            meta = {
              context: message.context,
              host: page.hostname || null,
              secure: page.protocol === 'https:',
              height: message.height,
              width: message.width,
            }
            break
          }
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
            toast({ tone: 'success', title: accountID ? '账号登录态已更新' : 'Gemini 账号已导入' })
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
  }, [accountID, client, proxy])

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
    <dialog
      ref={windowDialog}
      aria-label="浏览器登录"
      className="fixed inset-0 m-0 h-dvh max-h-none w-dvw max-w-none flex-col bg-surface text-foreground open:flex"
      onCancel={(event) => {
        event.preventDefault()
        onHide()
      }}
    >
      <header className="flex min-h-12 shrink-0 items-center gap-2 border-b border-control-edge px-3">
        <div className="flex h-8 min-w-0 flex-1 items-center gap-2 rounded-full border border-control-edge px-3 text-sm">
          {frame?.secure && <LockKeyhole size={14} className="shrink-0" aria-hidden />}
          <span className="truncate">{frame?.host ?? 'Gemini'}</span>
        </div>
        <span role="status" className="shrink-0 text-xs text-foreground-muted">
          {status === 'starting' && '正在打开登录页'}
          {status === 'waiting' && (error ? '导入失败' : '等待登录')}
          {status === 'saving' && '正在验证并导入'}
          {status === 'closed' && '窗口已断开'}
        </span>
        {status === 'waiting' && error && !pageDialog && (
          <Button
            size="sm"
            onClick={() => {
              send({ type: 'retry' })
            }}
          >
            重试导入
          </Button>
        )}
        {status !== 'closed' && (
          <Button size="sm" variant="ghost" onClick={onHide}>
            隐藏
          </Button>
        )}
        <Button size="sm" onClick={onClose}>
          {status === 'closed' ? '关闭' : '取消'}
        </Button>
      </header>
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
            : '[container-type:size] relative grid min-h-0 flex-1 place-items-center overflow-hidden bg-[#0e131a] p-2'
        }
      >
        <canvas
          ref={canvas}
          aria-label="登录浏览器画面"
          className={frame ? 'block touch-none outline-1 outline-white/20' : 'invisible'}
          style={
            frame
              ? {
                  aspectRatio: `${String(frame.width)} / ${String(frame.height)}`,
                  width: `min(${String(frame.width)}px, 100cqw, calc(100cqh * ${String(frame.width / frame.height)}))`,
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
          tabIndex={-1}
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
    </dialog>
  )
}
