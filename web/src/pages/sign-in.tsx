import { useQueryClient } from '@tanstack/react-query'
import { useState, type FormEvent } from 'react'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { signIn } from '@/lib/api'

export function SignIn() {
  const client = useQueryClient()
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)

  async function submit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault()
    const form = new FormData(e.currentTarget)
    setBusy(true)
    try {
      await signIn(String(form.get('token')), String(form.get('user')))
      setError('')
      await client.resetQueries()
    } catch (cause) {
      setError((cause as Error).message)
    } finally {
      setBusy(false)
    }
  }
  return (
    <main className="mx-auto max-w-sm px-4 pt-[15vh]">
      <Card className="p-6">
        <h1 className="mb-1 text-lg font-semibold">Sign in to OneMem</h1>
        <p className="mb-4 text-sm text-muted">The server keeps the token. This page can only read what the token may read.</p>
        <form onSubmit={submit} className="space-y-3">
          <label className="block space-y-1 text-sm font-medium">
            <span>Token</span>
            <Input name="token" type="password" autoComplete="off" required aria-describedby={error ? 'sign-in-error' : undefined} />
          </label>
          <label className="block space-y-1 text-sm font-medium">
            <span>User <span className="font-normal text-muted">(only for an application's token)</span></span>
            <Input name="user" autoComplete="off" />
          </label>
          {error && <p id="sign-in-error" role="alert" className="text-sm text-danger">{error}</p>}
          <Button type="submit" variant="primary" disabled={busy} className="w-full">Sign in</Button>
        </form>
      </Card>
    </main>
  )
}
