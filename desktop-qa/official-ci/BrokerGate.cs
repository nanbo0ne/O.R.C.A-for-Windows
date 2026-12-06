using System;
using System.Collections.Generic;
using System.Linq;
using System.Security.Cryptography;
using System.Text;
using System.Web.Script.Serialization;

// No production transport. Request bytes remain pending until a one-use permit
// signed by this run's operator key is decrypted and bound to this exact offer.
class BrokerGate : IDisposable {
    readonly JavaScriptSerializer json=new JavaScriptSerializer {MaxJsonLength=2097152};
    readonly RSA receiver=new RSACng(3072);
    public Func<object,Dictionary<string,object>,object> Encrypt;
    public Action<string,object> Publish;
    public Func<string,int,Dictionary<string,object>> Wait;
    public Dictionary<string,object> Context;
    public string Prompt;
    public string TicketNonce,ExpectedPath;public int Quantity;
    public bool Offline;
    readonly object sync=new object();
    int ordinal;long reserved;bool stopped;
    public int Settled;public bool ToolReturn;
    public long Generation;
    public long SendBefore;
    public string Failure;
    static string B64(byte[] b){return Convert.ToBase64String(b);}
    static byte[] Bytes(string s){return Encoding.UTF8.GetBytes(s);}
    static string Sha(byte[] raw){using(var h=SHA256.Create())return BitConverter.ToString(h.ComputeHash(raw)).Replace("-","").ToLowerInvariant();}
    static string S(Dictionary<string,object> d,string k){return Convert.ToString(d[k]);}
    static long TokenCount(object value){Need(value is int||value is long,"BROKER_TOKEN_NOT_INTEGER");long n=Convert.ToInt64(value);Need(n>=0,"BROKER_TOKEN_NEGATIVE");return n;}
    public static Dictionary<string,object> ReturnProof(int status,string requestId,byte[] raw){
        // Called only after the owned HTTP callback has read EOF and disposed
        // response/body. Project metadata only, never content or tool arguments.
        bool done=false;string finish=null,model=null;long input=-1,output=-1,cache=-1;
        var j=new JavaScriptSerializer {MaxJsonLength=2097152};
        foreach(string line in new UTF8Encoding(false,true).GetString(raw).Split('\n')){
            string text=line.Trim();if(text.Length==0)continue;
            Need(text.StartsWith("data:",StringComparison.Ordinal)&&!done,"BROKER_SSE_INVALID");
            text=text.Substring(5).Trim();if(text=="[DONE]"){done=true;continue;}
            var e=j.Deserialize<Dictionary<string,object>>(text);Need(!e.ContainsKey("error"),"BROKER_RESPONSE_ERROR");
            object v;if(e.TryGetValue("model",out v)){
                string m=Convert.ToString(v);Need(model==null||model==m,"BROKER_RESPONSE_MODEL_CHANGED");model=m;
            }
            if(e.TryGetValue("choices",out v))foreach(var choice in ((System.Collections.IEnumerable)v).Cast<Dictionary<string,object>>()){
                object f;if(choice.TryGetValue("finish_reason",out f)&&f!=null){
                    string current=Convert.ToString(f);Need(finish==null||finish==current,"BROKER_RESPONSE_FINISH_CHANGED");finish=current;
                }
            }
            if(e.TryGetValue("usage",out v)&&v is Dictionary<string,object>){
                var u=(Dictionary<string,object>)v;
                Need(u.ContainsKey("prompt_tokens")&&u.ContainsKey("completion_tokens"),"BROKER_RESPONSE_USAGE_MISSING");
                long nextInput=TokenCount(u["prompt_tokens"]),nextOutput=TokenCount(u["completion_tokens"]);
                Need(nextInput>=0&&nextOutput>=0&&(input<0||input==nextInput&&output==nextOutput),"BROKER_RESPONSE_USAGE_CHANGED");
                input=nextInput;output=nextOutput;
                object details;if(u.TryGetValue("prompt_tokens_details",out details)&&details is Dictionary<string,object>){
                    var d=(Dictionary<string,object>)details;object cached;
                    if(d.TryGetValue("cached_tokens",out cached)){
                        long nextCache=TokenCount(cached);Need(cache<0||cache==nextCache,"BROKER_CACHE_CHANGED");cache=nextCache;
                    }
                }
            }
        }
        Need(done&&(finish=="tool_calls"||finish=="stop")&&input>=0&&output>=0&&cache>=0&&cache<=input&&model=="lens-main","BROKER_COMPLETE_RETURN_UNPROVEN");
        return new Dictionary<string,object>{{"method","owned-http-eof-close-sse-v1"},{"status",status},{"request_id",requestId},
            {"response_sha256",Sha(raw)},{"completion",new {done=true,finish_reason=finish,model=model,input=input,output=output,cacheRead=cache}}};
    }
    static void Need(bool value,string code){if(!value)throw new InvalidOperationException(code);}
    string Canonical(object value){
        var map=value as Dictionary<string,object>;
        if(map!=null)return "{"+String.Join(",",map.Keys.OrderBy(k=>k,StringComparer.Ordinal).Select(k=>json.Serialize(k)+":"+Canonical(map[k])))+"}";
        var list=value as System.Collections.IEnumerable;
        if(list!=null&&!(value is string))return "["+String.Join(",",list.Cast<object>().Select(Canonical))+"]";
        return json.Serialize(value);
    }
    public string ReceiverPublic(){var p=receiver.ExportParameters(false);return B64(Bytes(json.Serialize(new {n=B64(p.Modulus),e=B64(p.Exponent)})));}
    public Dictionary<string,object> Open(Dictionary<string,object> e,string stage){
        var ctx=json.Deserialize<Dictionary<string,object>>(Encoding.UTF8.GetString(Convert.FromBase64String(S(e,"context"))));
        foreach(var k in new[]{"repo","run_id","attempt","version","challenge"})Need(S(ctx,k)==S(Context,k),"BROKER_CONTEXT");
        Need(S(ctx,"stage")==stage,"BROKER_STAGE");
        long now=DateTimeOffset.UtcNow.ToUnixTimeSeconds(),expires=Convert.ToInt64(ctx["expires"]);
        Need(expires>now&&expires<=now+300,"BROKER_EXPIRED");
        byte[] material=receiver.Decrypt(Convert.FromBase64String(S(e,"wrapped")),RSAEncryptionPadding.OaepSHA256);
        Need(material.Length==64,"BROKER_KEY");
        using(var h=new HMACSHA256(material.Skip(32).ToArray())){
            var expected=h.ComputeHash(Bytes(S(e,"context")+"."+S(e,"iv")+"."+S(e,"ciphertext")));
            var observed=Convert.FromBase64String(S(e,"mac"));
            Need(expected.Length==observed.Length&&expected.Zip(observed,(a,b)=>a^b).Aggregate(0,(a,b)=>a|b)==0,"BROKER_MAC");
        }
        using(var aes=Aes.Create()){
            aes.Key=material.Take(32).ToArray();aes.IV=Convert.FromBase64String(S(e,"iv"));
            using(var decrypt=aes.CreateDecryptor()){
                byte[] raw=Convert.FromBase64String(S(e,"ciphertext"));
                return json.Deserialize<Dictionary<string,object>>(Encoding.UTF8.GetString(decrypt.TransformFinalBlock(raw,0,raw.Length)));
            }
        }
    }
    public byte[] Forward(byte[] original,string credential,Func<byte[],string,Tuple<int,string,byte[]>> send){
        if(!System.Threading.Monitor.TryEnter(sync))throw new InvalidOperationException("BROKER_CONCURRENT");
        try{
            Need(!stopped&&ordinal<3,"BROKER_STOPPED");
            var body=json.Deserialize<Dictionary<string,object>>(Encoding.UTF8.GetString(original));
            var messages=((System.Collections.IEnumerable)body["messages"]).Cast<Dictionary<string,object>>().ToList();
            if(messages.Count(m=>S(m,"role")=="user"&&Convert.ToString(m["content"])==Prompt)!=1)throw new ArgumentException("BROKER_AUXILIARY");
            var returns=messages.Where(m=>S(m,"role")=="tool").ToList();
            if(ordinal==0)Need(returns.Count==0,"BROKER_PREEXISTING_HISTORY");
            else {
                var calls=messages.Where(m=>S(m,"role")=="assistant"&&m.ContainsKey("tool_calls")).SelectMany(m=>((System.Collections.IEnumerable)m["tool_calls"]).Cast<Dictionary<string,object>>()).ToList();
                Need(calls.Count==1&&returns.Count==1&&S(calls[0],"id")==S(returns[0],"tool_call_id"),"BROKER_TOOL_PAIR");
                var function=(Dictionary<string,object>)calls[0]["function"];
                var args=json.Deserialize<Dictionary<string,object>>(S(function,"arguments"));
                Need(S(function,"name")=="read_file"&&args.Count==1&&String.Equals(S(args,"path"),ExpectedPath,StringComparison.OrdinalIgnoreCase),"BROKER_TOOL_PATH");
                string result=Convert.ToString(returns[0]["content"]);
                Need(result.Contains("票据："+TicketNonce)&&result.Contains("数量："+Quantity),"BROKER_TOOL_CONTENT");
            }
            ordinal++;string offer=Guid.NewGuid().ToString("N"),originalHash=Sha(original);
            var context=new Dictionary<string,object>(Context);context["expires"]=DateTimeOffset.UtcNow.ToUnixTimeSeconds()+300;context["stage"]="broker-request";
            Publish("request-"+ordinal,Encrypt(new {ordinal=ordinal,offer=offer,original_sha256=originalHash,body=B64(original),
                credential_sha256=Sha(Bytes(credential)),prompt=Prompt,receiver_public=ReceiverPublic(),offline=Offline},context));
            var permit=Open(Wait("broker-permit",200),"broker-permit");
            Need(S(permit,"offer")==offer&&Convert.ToInt32(permit["ordinal"])==ordinal&&S(permit,"original_sha256")==originalHash,"BROKER_OFFER_BINDING");
            Need(Convert.ToBoolean(permit["offline"])==Offline,"BROKER_MODE");
            var wire=Convert.FromBase64String(S(permit,"wire"));
            Need(wire.Length>0&&wire.Length<=262144&&Sha(wire)==S(permit,"wire_sha256"),"BROKER_WIRE_HASH");
            var prepared=json.Deserialize<Dictionary<string,object>>(Encoding.UTF8.GetString(wire));
            var allowed=new[]{"model","messages","tools","stream","stream_options","max_tokens","n","reasoning_effort","chat_template_kwargs"};
            Need(prepared.Keys.All(allowed.Contains),"BROKER_UNKNOWN_FIELD");
            Need(Convert.ToString(prepared["model"])==Convert.ToString(body["model"])&&Convert.ToInt32(prepared["max_tokens"])<=128&&Convert.ToInt32(prepared["max_tokens"])>0,"BROKER_WIRE_SCOPE");
            var selected=((System.Collections.IEnumerable)prepared["tools"]).Cast<Dictionary<string,object>>().ToList();
            Need(selected.Count==1&&S((Dictionary<string,object>)selected[0]["function"],"name")=="read_file","BROKER_TOOL_SCOPE");
            Need(Canonical(prepared["messages"])==Canonical(body["messages"]),"BROKER_HISTORY_CHANGED");
            foreach(var k in body.Keys.Where(k=>k!="tools"&&k!="max_tokens"))Need(prepared.ContainsKey(k)&&Canonical(prepared[k])==Canonical(body[k]),"BROKER_ORIGINAL_FIELD_CHANGED");
            var originalTools=((System.Collections.IEnumerable)body["tools"]).Cast<Dictionary<string,object>>().Where(t=>S((Dictionary<string,object>)t["function"],"name")=="read_file").ToList();
            Need(originalTools.Count==1&&Canonical(selected[0])==Canonical(originalTools[0]),"BROKER_TOOL_SCHEMA_CHANGED");
            Need(Convert.ToBoolean(permit["identity_verified"]),"BROKER_IDENTITY_UNVERIFIED");
            Generation=Convert.ToInt64(permit["generation"]);Need(Generation>0,"BROKER_GENERATION");
            long amount=Convert.ToInt64(permit["reserved_micros"]);
            Need(amount>0&&reserved+amount<=10000,"BROKER_CENT_LIMIT");reserved+=amount;
            long expires=Convert.ToInt64(permit["send_before"]),now=DateTimeOffset.UtcNow.ToUnixTimeSeconds();
            Need(now<expires&&expires<=now+90,"BROKER_SEND_EXPIRED");
            SendBefore=expires;
            var response=send(wire,S(permit,"idempotency"));
            Need(response.Item2==S(permit,"request_id"),"BROKER_RESPONSE_ID");
            object transport=Offline?null:ReturnProof(response.Item1,response.Item2,response.Item3);
            context=new Dictionary<string,object>(Context);context["stage"]="broker-result";context["expires"]=DateTimeOffset.UtcNow.ToUnixTimeSeconds()+300;
            Publish("result-"+ordinal,Encrypt(new {ordinal=ordinal,offer=offer,wire_sha256=Sha(wire),status=response.Item1,
                request_id=response.Item2,response_sha256=Sha(response.Item3),offline=Offline,transport=transport},context));
            var settled=Open(Wait("broker-settled",180),"broker-settled");
            Need(Convert.ToBoolean(settled["offline"])==Offline,"BROKER_SETTLEMENT_MODE");
            Need(S(settled,"offer")==offer&&Convert.ToInt32(settled["ordinal"])==ordinal&&S(settled,"wire_sha256")==Sha(wire)&&
                S(settled,"request_id")==response.Item2&&Convert.ToBoolean(settled["balanced"])&&Convert.ToInt64(settled["charged_micros"])<=amount&&Convert.ToInt64(settled["charged_micros"])>=0,"BROKER_SETTLEMENT");
            Need(response.Item1==200,"BROKER_RESPONSE_STATUS");Settled++;
            ToolReturn=messages.Any(m=>S(m,"role")=="tool");
            return response.Item3;
        }catch(ArgumentException){throw;}catch(InvalidOperationException error){Failure=error.Message;stopped=true;throw;}catch{Failure="BROKER_TRANSPORT_FAILURE";stopped=true;throw;}
        finally{System.Threading.Monitor.Exit(sync);}
    }
    public void Dispose(){stopped=true;receiver.Dispose();}
    public static int SelfTest(){
        string terminal="data: {\"model\":\"lens-main\",\"choices\":[{\"finish_reason\":\"tool_calls\"}],\"usage\":{\"prompt_tokens\":2731,\"completion_tokens\":47,\"prompt_tokens_details\":{\"cached_tokens\":0}}}\n\ndata: [DONE]\n\n";
        ReturnProof(200,"request:synthetic",Bytes(terminal));
        foreach(string broken in new[]{terminal.Replace("[DONE]","{}"),terminal.Replace("tool_calls","length"),terminal.Replace("cached_tokens","unknown"),terminal.Replace("lens-main","other"),terminal.Replace(":2731",":2731.1")}){
            try{ReturnProof(200,"request:synthetic",Bytes(broken));return 73;}catch(InvalidOperationException){}
        }
        foreach(string failure in new[]{"none","identity","hash","history","mode","expired","overbudget"})using(var gate=new BrokerGate()){
            var j=new JavaScriptSerializer();string original="{\"model\":\"lens-main\",\"messages\":[{\"role\":\"user\",\"content\":\"synthetic\"}],\"tools\":[{\"type\":\"function\",\"function\":{\"name\":\"read_file\"}}]}";
            gate.Context=new Dictionary<string,object>{{"repo","test/qa"},{"run_id","123456"},{"attempt","1"},{"version","3.0.20"},{"challenge",new string('a',64)}};
            gate.Prompt="synthetic";gate.Offline=true;Dictionary<string,object> offer=null;bool sent=false;
            gate.Encrypt=(value,context)=>value;
            gate.Publish=(name,value)=>{if(name.StartsWith("request-"))offer=j.Deserialize<Dictionary<string,object>>(j.Serialize(value));};
            gate.Wait=(kind,seconds)=>{
                var body=j.Deserialize<Dictionary<string,object>>(original);body["max_tokens"]=128;
                if(failure=="history")body["messages"]=new[]{new {role="user",content="changed"}};
                byte[] wire=Bytes(j.Serialize(body));
                var payload=new Dictionary<string,object>{{"offer",offer["offer"]},{"ordinal",1},{"wire_sha256",failure=="hash"?new string('0',64):Sha(wire)},
                    {"original_sha256",Sha(Bytes(original))},{"offline",failure!="mode"},{"identity_verified",failure!="identity"},{"generation",901},
                    {"wire",B64(wire)},{"reserved_micros",failure=="overbudget"?10001:100},{"send_before",DateTimeOffset.UtcNow.ToUnixTimeSeconds()+(failure=="expired"?-1:30)},
                    {"idempotency","synthetic-id"},{"request_id","synthetic-id"},{"balanced",true},{"charged_micros",50}};
                var context=new Dictionary<string,object>(gate.Context);context["stage"]=kind;context["expires"]=DateTimeOffset.UtcNow.ToUnixTimeSeconds()+60;
                var material=new byte[64];var iv=new byte[16];using(var rng=RandomNumberGenerator.Create()){rng.GetBytes(material);rng.GetBytes(iv);}
                byte[] encrypted;using(var aes=Aes.Create()){aes.Key=material.Take(32).ToArray();aes.IV=iv;using(var transform=aes.CreateEncryptor()){byte[] raw=Bytes(j.Serialize(payload));encrypted=transform.TransformFinalBlock(raw,0,raw.Length);}}
                var envelope=new Dictionary<string,object>{{"context",B64(Bytes(j.Serialize(context)))},{"iv",B64(iv)},{"ciphertext",B64(encrypted)},
                    {"wrapped",B64(gate.receiver.Encrypt(material,RSAEncryptionPadding.OaepSHA256))}};
                using(var h=new HMACSHA256(material.Skip(32).ToArray()))envelope["mac"]=B64(h.ComputeHash(Bytes(S(envelope,"context")+"."+S(envelope,"iv")+"."+S(envelope,"ciphertext"))));
                return envelope;
            };
            try{
                gate.Forward(Bytes(original),"synthetic-key",(wire,idem)=>{sent=true;return Tuple.Create(200,idem,Bytes("done"));});
                if(failure!="none"||!sent||gate.Settled!=1)return 71;
            }catch(InvalidOperationException){if(failure=="none"||sent)return 72;}
        }
        return 0;
    }
}
