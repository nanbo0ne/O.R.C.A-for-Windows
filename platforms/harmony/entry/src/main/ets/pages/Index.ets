import { http } from '@kit.NetworkKit';
import { fileIo as fs, picker } from '@kit.CoreFileKit';
import { execute, endpoint, Message, requestBody, ToolCall } from './Agent';

interface Model {
  id: string;
}
interface Choice {
  message: Message;
}
interface Response {
  data?: Model[];
  choices?: Choice[];
}
interface Headers {
  'Content-Type': string;
  Authorization?: string;
}

@Entry
@Component
struct Index {
  @State address: string = '';
  @State secret: string = '';
  @State model: string = '';
  @State models: string[] = [];
  @State draft: string = '';
  @State rows: Message[] = [];
  @State busy: boolean = false;
  @State notice: string = '';
  @State documentName: string = '';
  @State compact: boolean = false;
  @State settings: boolean = true;
  private doc: string = '';
  private scroller: Scroller = new Scroller();
  private current?: http.HttpRequest;
  private generation: number = 0;
  private pending: string = '';

  restoreQuestion(): void {
    if (!this.pending) return;
    this.rows = this.rows.slice(0, -1);
    this.draft = this.pending;
    this.pending = '';
  }

  stop(): void {
    this.generation++;
    this.restoreQuestion();
    const req = this.current;
    this.current = undefined;
    this.busy = false;
    this.notice = '已取消';
    if (req) req.destroy();
  }

  aboutToDisappear(): void {
    this.stop();
    this.secret = '';
  }

  reset(): void {
    this.rows = [];
    this.doc = '';
    this.documentName = '';
    this.draft = '';
    this.notice = '';
  }

  async request(path: string, body: string = ''): Promise<Response> {
    const root = endpoint(this.address);
    if (!root) throw new Error('请填写 HTTPS 网关地址，不要包含密钥或查询参数。');
    const headers: Headers = { 'Content-Type': 'application/json' };
    if (this.secret.trim()) headers.Authorization = 'Bearer ' + this.secret.trim();
    const client = http.createHttp();
    this.current = client;
    try {
      const options: http.HttpRequestOptions = {
        method: body ? http.RequestMethod.POST : http.RequestMethod.GET,
        header: headers, expectDataType: http.HttpDataType.STRING, usingCache: false,
        connectTimeout: 15000, readTimeout: 120000, maxLimit: 4194304
      };
      if (body) options.extraData = body;
      const response = await client.request(root + path, options);
      if (response.responseCode !== 200) {
        const code = response.responseCode;
        const tip = code === 401 || code === 403 ? '请检查密钥和访问权限' :
          code === 404 ? '请检查服务路径，或手动填写模型 ID' :
          code === 429 ? '请求过多或额度不足' : '请检查模型、请求格式和服务状态';
        throw new Error('HTTP ' + code + ' · ' + tip);
      }
      return JSON.parse(response.result as string) as Response;
    } finally {
      if (this.current === client) {
        this.current = undefined;
        client.destroy();
      }
    }
  }

  failure(e: Error): string {
    if (/^(HTTP \d{3} · |请填写 HTTPS|没有可用模型|未收到回复|工具请求异常|工具调用已达上限)/.test(e.message)) return e.message;
    return '访问失败，请检查网络、证书、网关地址和响应格式。';
  }

  async discover(): Promise<void> {
    if (this.busy) return;
    this.busy = true;
    const id = ++this.generation;
    this.notice = '正在读取模型…';
    this.models = [];
    try {
      const result = await this.request('/models');
      if (id !== this.generation) return;
      if (!Array.isArray(result.data)) throw new Error('没有可用模型，请手动输入 ID。');
      const names = result.data.map((item: Model): string => item.id)
        .filter((name: string): boolean => typeof name === 'string' && name.trim().length > 0);
      if (names.length === 0) throw new Error('没有可用模型，请手动输入 ID。');
      this.models = names;
      this.notice = '可选模型 · ' + names.length;
    } catch (e) {
      if (id === this.generation) this.notice = this.failure(e as Error);
    } finally {
      if (id === this.generation) this.busy = false;
    }
  }

  async attach(): Promise<void> {
    if (this.busy) return;
    this.busy = true;
    const id = ++this.generation;
    try {
      const options = new picker.DocumentSelectOptions();
      options.maxSelectNumber = 1;
      const files = await new picker.DocumentViewPicker().select(options);
      if (id !== this.generation || files.length === 0) return;
      const uri = files[0];
      const name = decodeURIComponent(uri.slice(uri.lastIndexOf('/') + 1));
      if (!/\.(txt|md|csv|json|log|ts|js|go|py)$/i.test(name)) throw new Error('type');
      const file = fs.openSync(uri, fs.OpenMode.READ_ONLY);
      try {
        const size = fs.statSync(file.fd).size;
        if (size < 1 || size > 262144) throw new Error('size');
        const contents = fs.readTextSync(uri, { length: size });
        if (!contents || contents.includes('\u0000')) throw new Error('text');
        this.doc = contents;
        this.documentName = name;
        this.notice = '';
      } finally {
        fs.closeSync(file);
      }
    } catch (_) {
      if (id === this.generation) this.notice = '未添加文件。仅支持 256 KiB 以内的 UTF-8 文本、代码、Markdown、CSV 或 JSON。';
    } finally {
      if (id === this.generation) this.busy = false;
    }
  }

  scrollEnd(): void {
    setTimeout((): void => { this.scroller.scrollEdge(Edge.Bottom); }, 40);
  }

  async send(): Promise<void> {
    if (this.busy || !this.draft.trim()) return;
    if (!endpoint(this.address) || !this.model.trim()) {
      this.settings = true;
      this.notice = '请先填写 HTTPS 网关和模型 ID。';
      return;
    }
    const id = ++this.generation;
    const question: Message = { role: 'user', content: this.draft.trim() };
    this.pending = this.draft;
    const prior = this.rows;
    const messages: Message[] = prior.slice(-12).concat([question]);
    this.rows = prior.concat([question]);
    this.draft = '';
    this.scrollEnd();
    this.busy = true;
    if (this.compact) this.settings = false;
    try {
      for (let step = 0; step <= 4; step++) {
        this.notice = step === 0 ? '正在生成…' : '已读取文档 · 第 ' + step + ' 次';
        const result = await this.request('/chat/completions',
          requestBody(this.model.trim(), messages, this.doc.length, step < 4));
        if (id !== this.generation) return;
        const answer = result.choices?.[0]?.message;
        if (!answer) throw new Error('未收到回复，请核对接口格式。');
        const calls = answer.tool_calls;
        if (!calls || calls.length === 0) {
          if (typeof answer.content !== 'string' || !answer.content.trim()) throw new Error('未收到回复，请检查模型设置。');
          const row: Message = { role: 'assistant', content: answer.content };
          this.rows = this.rows.concat([row]);
          this.pending = '';
          this.notice = step ? '本轮读取文档 ' + step + ' 次' : '';
          this.scrollEnd();
          return;
        }
        if (step === 4) throw new Error('工具调用已达上限，请缩小文档范围。');
        if (!this.doc || !Array.isArray(calls) || calls.length > 3) throw new Error('工具请求异常，已停止。');
        const turn: Message = { role: 'assistant', content: answer.content ?? '', tool_calls: calls };
        if (answer.reasoning_content) turn.reasoning_content = answer.reasoning_content;
        messages.push(turn);
        calls.forEach((call: ToolCall) => {
          const reply: Message = { role: 'tool', tool_call_id: call.id, content: execute(call, this.doc) };
          messages.push(reply);
        });
      }
    } catch (e) {
      if (id === this.generation) this.notice = this.failure(e as Error);
    } finally {
      if (id === this.generation) {
        this.restoreQuestion();
        this.busy = false;
      }
    }
  }

  @Builder
  sidebar() {
    Column({ space: 12 }) {
      Text('模型连接').fontSize(18).fontWeight(FontWeight.Bold)
      Text('OpenAI 兼容网关').fontSize(13).fontColor('#485464')
      TextInput({ placeholder: 'https://gateway.example/v1', text: this.address })
        .onChange((value: string) => { this.address = value; this.models = []; this.model = ''; this.secret = ''; })
        .enabled(!this.busy && this.rows.length === 0)
      TextInput({ placeholder: 'API Key · 仅本次运行', text: this.secret }).type(InputType.Password)
        .onChange((value: string) => { this.secret = value; this.models = []; }).enabled(!this.busy)
      Button('读取模型').onClick(() => { this.discover(); }).enabled(!this.busy && endpoint(this.address).length > 0)
      if (this.models.length) {
        Select(this.models.map((name: string): SelectOption => ({ value: name })))
          .value(this.model || '选择模型').onSelect((index: number) => { this.model = this.models[index]; })
          .enabled(!this.busy)
      }
      TextInput({ text: this.model, placeholder: '模型 ID' }).onChange((value: string) => { this.model = value; })
        .enabled(!this.busy)
      Text(this.rows.length ? '更换网关前请新建会话。' : '会话和密钥仅保存在内存中。').fontSize(13).fontColor('#576578')
      Text('实验版本 · 未经真机实测').fontSize(13).fontColor('#93571B')
    }.alignItems(HorizontalAlign.Start).width('100%').padding(20)
  }

  build() {
    Column() {
      Row({ space: 12 }) {
        Button('模型').type(ButtonType.Normal).borderRadius(7).onClick(() => { this.settings = !this.settings; })
        Text('O.R.C.A. Studio').fontWeight(FontWeight.Bold).fontSize(18).layoutWeight(1)
        Button('新建会话').enabled(!this.busy).onClick(() => { this.reset(); })
      }.width('100%').padding(14).backgroundColor('#F5F7FA')
      Row() {
        if (this.settings) {
          Scroll() { this.sidebar() }.width(this.compact ? '100%' : 290).height('100%')
            .align(Alignment.TopStart).backgroundColor('#F5F7FA')
        }
        if (!this.compact || !this.settings) {
          Column({ space: 12 }) {
            Scroll(this.scroller) {
              Column({ space: 18 }) {
                if (!this.rows.length) {
                  Text('今天想完成什么？').fontSize(26).fontWeight(FontWeight.Bold).margin({ top: 64, bottom: 8 })
                  Text(this.model || '连接模型后即可开始').fontColor('#576578')
                }
                ForEach(this.rows, (row: Message) => {
                  Column({ space: 6 }) {
                    Text(row.role === 'user' ? '我' : 'O.R.C.A.').fontColor('#3263BB').fontSize(13)
                    Text(row.content).fontSize(16).lineHeight(25).copyOption(CopyOptions.LocalDevice)
                  }.width('100%').alignItems(HorizontalAlign.Start)
                }, (row: Message, i: number) => i.toString() + row.role)
              }.width('100%')
            }.layoutWeight(1).align(Alignment.TopStart)
            if (this.documentName) {
              Row() {
                Text(this.documentName + ' · 发送后模型可读取文件片段').layoutWeight(1).fontSize(14)
                Button('移除').enabled(!this.busy).onClick(() => { this.doc = ''; this.documentName = ''; })
              }.width('100%')
            }
            TextArea({ placeholder: '输入问题…', text: this.draft }).height(100).maxLength(16000)
              .enabled(!this.busy).onChange((value: string) => { this.draft = value; })
            Row({ space: 10 }) {
              Button('选择文本文件').enabled(!this.busy).onClick(() => { this.attach(); })
              Blank()
              if (!this.busy) {
                Button('发送').enabled(this.draft.trim().length > 0).onClick(() => { this.send(); })
              }
            }.width('100%')
          }.layoutWeight(1).height('100%').padding(20)
        }
      }.layoutWeight(1).width('100%')
      Row() {
        Text(this.notice || this.model || 'HarmonyOS PC · Preview').fontSize(13).fontColor('#485464').layoutWeight(1)
        if (this.busy) {
          Button('停止').onClick(() => { this.stop(); })
        } else if (this.compact && this.settings) {
          Button('返回对话').onClick(() => { this.settings = false; })
        }
      }.width('100%').padding(12)
    }.width('100%').height('100%').backgroundColor('#FFFFFF')
      .onAreaChange((_old: Area, now: Area) => { this.compact = Number(now.width) < 700; })
  }
}
