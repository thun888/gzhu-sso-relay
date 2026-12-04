import Cap from "@cap.js/widget"

// wasm 地址在 index.html 的内联脚本里设置：widget 在模块求值时就开始预取，
// 在这里赋值已经太晚，会落到库内置的 jsdelivr 地址并被 CSP 拦掉。

let cap: Cap | null = null
// token 在服务端一次性消费，取走后立刻 reset，否则 widget 会反复提交同一个旧 token。
// 账号、扫码、通行密钥共用一个实例，串行取号避免两个流程拿到同一个 token。
let chain: Promise<unknown> = Promise.resolve()

export function takePowToken(): Promise<string | null> {
  const next = chain.then(async () => {
    try {
      cap ??= new Cap({ apiEndpoint: "/api/pow/" })
      const result = await cap.solve()
      return result.success && result.token ? result.token : null
    } catch {
      return null
    } finally {
      cap?.reset()
    }
  })
  chain = next
  return next
}
