using System;
using System.Collections;
using System.Collections.Generic;
using System.Linq;
using System.Text;
using System.Web.Script.Serialization;

// A deterministic peer, not a model. Only the exact run's user message can
// advance this exchange; background/title requests never count as user work.
class SyntheticExchange {
    readonly object sync=new object();
    readonly JavaScriptSerializer json=new JavaScriptSerializer {MaxJsonLength=524288};
    public readonly string Marker,Nonce,FileName="ticket.txt",CallId;
    public string Prompt;
    public readonly int Quantity;
    public string ToolPath="ticket.txt";
    public readonly List<byte[]> Bodies=new List<byte[]>();
    public int AuxiliaryDenied;
    public bool ToolReturnVerified;
    public SyntheticExchange(string marker,string nonce,int quantity){
        Marker=marker;Nonce=nonce;Quantity=quantity;CallId="qa_read_"+marker;
        Prompt="["+marker+"] 只调用一次 read_file 读取当前工作区 ticket.txt。禁止其他工具、网络和写文件。最终只输出 JSON：ticket 与 quantity，quantity 为整数。不要解释。";
    }
    string Get(Dictionary<string,object> d,string key){object v;return d.TryGetValue(key,out v)?Convert.ToString(v):"";}
    List<Dictionary<string,object>> Rows(object value){return ((IEnumerable)value).Cast<Dictionary<string,object>>().ToList();}
    public string Reply(byte[] raw){lock(sync){
        var request=json.Deserialize<Dictionary<string,object>>(Encoding.UTF8.GetString(raw));
        object value;
        if(!request.TryGetValue("messages",out value)){AuxiliaryDenied++;return null;}
        var messages=Rows(value);
        if(messages.Count(m=>Get(m,"role")=="user"&&Get(m,"content")==Prompt)!=1){AuxiliaryDenied++;return null;}
        if(Get(request,"model")!="lens-main"||Bodies.Count>=2)throw new InvalidOperationException("SYNTHETIC_REQUEST_SCOPE");
        if(!request.TryGetValue("tools",out value)||!Rows(value).Any(t=>Get(t,"type")=="function"&&Get((Dictionary<string,object>)t["function"],"name")=="read_file"))throw new InvalidOperationException("READ_TOOL_ABSENT");
        var returned=messages.Where(m=>Get(m,"role")=="tool").ToList();
        object delta;string finish;
        if(Bodies.Count==0){
            if(returned.Count!=0)throw new InvalidOperationException("PREEXISTING_TOOL_HISTORY");
            delta=new {role="assistant",tool_calls=new[]{new {index=0,id=CallId,type="function",function=new {name="read_file",arguments=json.Serialize(new {path=ToolPath})}}}};
            finish="tool_calls";
        }else{
            var calls=messages.Where(m=>Get(m,"role")=="assistant"&&m.ContainsKey("tool_calls")).SelectMany(m=>Rows(m["tool_calls"])).ToList();
            if(calls.Count!=1||Get(calls[0],"id")!=CallId||Get((Dictionary<string,object>)calls[0]["function"],"name")!="read_file")throw new InvalidOperationException("TOOL_CALL_HISTORY_MISMATCH");
            var args=json.Deserialize<Dictionary<string,object>>(Get((Dictionary<string,object>)calls[0]["function"],"arguments"));
            if(args.Count!=1||Get(args,"path")!=ToolPath||returned.Count!=1||Get(returned[0],"tool_call_id")!=CallId)throw new InvalidOperationException("TOOL_RETURN_ID_MISMATCH");
            string body=Get(returned[0],"content");
            if(!body.Contains("票据："+Nonce)||!body.Contains("数量："+Quantity)){
                if(body.Contains("cannot find")||body.Contains("no such file"))throw new InvalidOperationException("SYNTHETIC_FILE_NOT_FOUND");
                if(body.Contains("denied")||body.Contains("denial"))throw new InvalidOperationException("SYNTHETIC_FILE_DENIED");
                if(body.Contains("interrupt")||body.Contains("cancel"))throw new InvalidOperationException("SYNTHETIC_FILE_INTERRUPTED");
                throw new InvalidOperationException("ACTUAL_FILE_CONTENT_MISSING");
            }
            ToolReturnVerified=true;
            delta=new {role="assistant",content=json.Serialize(new {ticket=Nonce,quantity=Quantity})};finish="stop";
        }
        Bodies.Add((byte[])raw.Clone());
        Func<object,string,string> chunk=(d,f)=>"data: "+json.Serialize(new {id="qa-synthetic",@object="chat.completion.chunk",created=1,model="lens-main",choices=new[]{new {index=0,delta=d,finish_reason=f}}})+"\n\n";
        return chunk(delta,null)+chunk(new {},finish)+"data: [DONE]\n\n";
    }}
    public static int SelfTest(){
        var s=new SyntheticExchange("marker","nonce",123);var j=new JavaScriptSerializer();
        Func<object,byte[]> raw=o=>Encoding.UTF8.GetBytes(j.Serialize(o));
        var tools=new[]{new {type="function",function=new {name="read_file"}}};
        if(s.Reply(raw(new {model="lens-main",messages=new[]{new {role="system",content=s.Prompt}},tools=tools}))!=null)return 41;
        var first=new {role="user",content=s.Prompt};
        if(!s.Reply(raw(new {model="lens-main",messages=new[]{first},tools=tools})).Contains("tool_calls"))return 42;
        var call=new {id=s.CallId,type="function",function=new {name="read_file",arguments="{\"path\":\"ticket.txt\"}"}};
        var history=new object[]{first,new {role="assistant",tool_calls=new[]{call}},new {role="tool",tool_call_id=s.CallId,content="1→票据：nonce\n2→数量：123"}};
        if(!s.Reply(raw(new {model="lens-main",messages=history,tools=tools})).Contains("[DONE]")||!s.ToolReturnVerified||s.Bodies.Count!=2)return 43;
        try{s.Reply(raw(new {model="lens-main",messages=history,tools=tools}));return 44;}catch(InvalidOperationException){}
        var bad=new SyntheticExchange("other","secret",12);
        bad.Reply(raw(new {model="lens-main",messages=new[]{new {role="user",content=bad.Prompt}},tools=tools}));
        try{bad.Reply(raw(new {model="lens-main",messages=new object[]{new {role="user",content=bad.Prompt},new {role="tool",tool_call_id=bad.CallId,content="wrong"}},tools=tools}));return 45;}catch(InvalidOperationException){}
        return 0;
    }
}
