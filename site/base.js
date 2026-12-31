// Language, theme and copy buttons, for all pages.
{
const root=document.documentElement,$=i=>document.getElementById(i),store=(k,v)=>{try{localStorage[k]=v}catch{}};
const lang=l=>{root.dataset.l=root.lang=l;$('lang').textContent=l==='en'?'中文':'English';$('lang').lang=l==='en'?'zh-CN':'en-GB';store('shrewsLang',l)};
$('lang').onclick=()=>{lang(root.dataset.l==='en'?'zh':'en');dispatchEvent(new Event('lang'))};lang(root.dataset.l);
$('theme').onclick=()=>{const dark=root.dataset.theme?root.dataset.theme==='dark':matchMedia('(prefers-color-scheme:dark)').matches;store('shrewsTheme',root.dataset.theme=dark?'light':'dark');dispatchEvent(new Event('theme'))};
document.addEventListener('click',e=>{const b=e.target.closest('.cp');if(!b)return;
const c=b.previousElementSibling,h=b.dataset.h??=b.innerHTML,pick=()=>getSelection().selectAllChildren(c);
if(!navigator.clipboard)return pick();
navigator.clipboard.writeText(c.textContent).then(()=>{b.textContent=root.dataset.l==='zh'?'已复制':'Copied';setTimeout(()=>b.innerHTML=h,1500)},pick)});
}
