import docx, openpyxl, pptx
from docx.shared import Pt
from pptx.util import Inches
# DOCX
d = docx.Document()
d.add_heading('值班手册', 0)
d.add_heading('1 磁盘满处理', level=1)
d.add_paragraph('当 /var 使用率超过 90% 时，先确认是哪个目录占用最多。')
d.add_paragraph('登录主机执行 du -sh /var/*', style='List Number')
d.add_paragraph('清理 7 天前的日志', style='List Number')
d.add_heading('1.1 常用命令', level=2)
t = d.add_table(rows=3, cols=3)
for i,row in enumerate([['命令','作用','风险'],['df -h','看磁盘','无'],['journalctl --vacuum-time=7d','清日志','低']]):
    for j,v in enumerate(row): t.cell(i,j).text = v
d.add_heading('2 联系人', level=1)
d.add_paragraph('数据库负责人：张三，电话 13800000000。')
d.save('handbook.docx')
# XLSX
wb = openpyxl.Workbook(); ws = wb.active; ws.title = '容量表'
ws.append(['主机','IP','CPU','内存GB','磁盘使用率'])
for i in range(1,121): ws.append([f'web{i:03d}', f'10.0.0.{i}', 4, 8, round(0.3+i*0.005,3)])
ws['F1'] = '合计'; ws['F2'] = '=SUM(D2:D121)'
ws2 = wb.create_sheet('说明'); ws2['A1'] = '本表每周一更新'
wb.save('capacity.xlsx')
# PPTX
p = pptx.Presentation()
s = p.slides.add_slide(p.slide_layouts[0]); s.shapes.title.text = '网络拓扑'; s.placeholders[1].text = '2026 年 12 月'
s = p.slides.add_slide(p.slide_layouts[1]); s.shapes.title.text = '核心交换机'; s.placeholders[1].text = '两台核心交换机做堆叠\n上联防火墙'
s.notes_slide.notes_text_frame.text = '讲到这里要提醒：堆叠线不能拔。'
s = p.slides.add_slide(p.slide_layouts[5]); s.shapes.title.text = '地址规划'
tbl = s.shapes.add_table(3,2,Inches(1),Inches(2),Inches(6),Inches(1.5)).table
for i,row in enumerate([['网段','用途'],['10.0.0.0/24','Web'],['10.0.1.0/24','DB']]):
    for j,v in enumerate(row): tbl.cell(i,j).text = v
p.save('topology.pptx')
print('ok')
