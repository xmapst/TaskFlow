let csrf = ''

export function setSessionProof(proof: string): void {
  csrf = proof
}

export function sessionHeaders(): Record<string, string> {
  return csrf ? { 'X-TaskFlow-CSRF': csrf } : {}
}

export function sessionProtocols(): string[] {
  return csrf ? ['taskflow.session.v1', `taskflow.csrf.${csrf}`] : []
}
