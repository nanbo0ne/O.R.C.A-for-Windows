// Host-only unit tests. ArkUI rendering and native permission prompts require a device.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const ts = require('../desktop/frontend/node_modules/typescript')
const source = name => fs.readFileSync(path.join(__dirname,'../platforms/harmony/entry/src/main/ets/pages',name+'.ets'),'utf8')
function transpile(text) {
  return ts.transpileModule(text, { compilerOptions: {
    target:ts.ScriptTarget.ES2022, module:ts.ModuleKind.CommonJS
  }}).outputText
}
const agent={}
new Function('exports',transpile(source('Agent')))(agent)
for(const [url,expected] of [
  [' test.invalid ', 'https://test.invalid/v1'],
  ['https://test.invalid/gateway/v1/chat/completions/', 'https://test.invalid/gateway/v1'],
  ['test.invalid:8090/models', 'https://test.invalid:8090/v1'],
  ['http://example.org',''],['https://user:pass@example.org',''],['https://example.org/?key=example',''],
  ['file:///tmp/demo',''],['https://example.org/../test','']
]) assert.equal(agent.endpoint(url),expected)
function tool(args,name='read_document') {
  return {type:'function',id:'call-1',function:{name,arguments:JSON.stringify(args)}}
}
assert.equal(agent.execute(tool({},'exec_command'),'demo'),'Tool not available')
assert.equal(agent.execute(tool({}),''),'Tool not available')
assert.equal(agent.execute(tool({start:-1}),'ab'),'Invalid offset')
assert.equal(agent.execute(tool({term:'not here'}),'ab'),'No match')
const doc='p'.repeat(3499)+'\u{1f4c1}end'
assert(agent.execute(tool({}),doc).endsWith('\u{1f4c1}'))
assert(agent.execute(tool({start:3500}),doc).endsWith('\u{1f4c1}end'))
const body=JSON.parse(agent.requestBody('synthetic',[],0,true))
assert.equal(body.tools,undefined)
assert.equal(body.stream,false)

// Compile the actual controller methods without decorators or declarative ArkUI syntax.
const controller=source('Index').split('@Builder')[0]
 .replace(/^import .*$/gm,'').replace('@Entry','').replace('@Component','')
 .replace('struct Index','class Index').replaceAll('@State ','')+'}\nreturn Index'
const Model = new Function('endpoint','requestBody','execute','Scroller','Edge',transpile(controller))(
 agent.endpoint,agent.requestBody,agent.execute,class {scrollEdge(){}},{Bottom:0})
const answer=(content,tool_calls)=>({choices:[{message:{role:'assistant',content,tool_calls}}]})
;(async()=>{
 const m=new Model()
 m.address='example.invalid'
 m.secret='dummy-example'
 m.model='mock'
 m.draft='summarize'
 m.doc='synthetic document'
 const calls=[]
 m.request=async (url,payload)=>{
  calls.push(JSON.parse(payload))
  assert(!payload.includes('dummy-example'))
  return calls.length===1?answer('',[tool({term:'synthetic'})]):answer('ok')
 }
 await m.send()
 assert.equal(calls.length,2)
 assert.equal(calls[0].tools[0].function.name,'read_document')
 assert(!JSON.stringify(calls[0]).includes('synthetic document'))
 assert(calls[1].messages.at(-1).content.includes('synthetic document'))
 assert.equal(calls[1].messages.at(-1).tool_call_id,'call-1')
 assert.equal(m.rows.length,2)
 m.draft='  cancel  '
 let release
 m.request=()=>new Promise(resolve=>{release=resolve})
 const old=m.send()
 m.stop()
 assert.equal(m.draft,'  cancel  ')
 assert.equal(m.rows.length,2)
 m.draft='new'
 m.request=async()=>answer('second')
 await m.send()
 release(answer('stale'))
 await old
 assert.equal(m.rows.length,4)
 assert.equal(m.rows.at(-1).content,'second')
 m.request=async()=>{throw Error('never print upstream raw text')}
 m.draft='retry'
 await m.send()
 assert.equal(m.draft,'retry')
 assert(!m.notice.includes('never print'))
 let count=0
 m.request=async()=>{count++;return answer('',[tool({})])}
 await m.send()
 assert.equal(count,5)
 assert.equal(m.rows.length,4)
 assert.equal(m.draft,'retry')
 m.reset()
 assert.equal(m.doc,'')
 assert.deepEqual(m.rows,[])
 console.log('HarmonyOS PC: gateway, document, tool loop, failure, limit, cancellation and late response OK')
})().catch(err=>{console.error(err);process.exitCode=1})
